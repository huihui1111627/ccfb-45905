// Command windowbench 运行窗口算子的差分校验、性能/内存基准，
// 生成可视化页面所需的数据文件，并可启动内嵌的静态页面服务。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"windowbench/internal/bench"
	"windowbench/internal/data"
	"windowbench/internal/web"
	"windowbench/internal/window"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "correctness":
		cmdCorrectness(os.Args[2:])
	case "bench":
		cmdBench(os.Args[2:])
	case "trace":
		cmdTrace(os.Args[2:])
	case "serve":
		cmdServe(os.Args[2:])
	case "all":
		dir := parseOutDir(os.Args[2:])
		runAll(dir)
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `windowbench — 窗口函数执行算子基准

用法:
  windowbench correctness [-out 目录]   全帧×全聚合×三引擎差分校验
  windowbench bench [-out 目录]         耗时/内存/落盘曲线
  windowbench trace [-out 目录]         生成滑动动画轨迹
  windowbench all   [-out 目录]         以上全部
  windowbench serve [-addr :8080] [-dir 数据目录]  启动可视化页面
`)
}

func parseOutDir(args []string) string {
	fs := flag.NewFlagSet("out", flag.ContinueOnError)
	out := fs.String("out", "webdata", "输出目录")
	_ = fs.Parse(args)
	return *out
}

func spillCfg() window.SpillConfig {
	return window.SpillConfig{
		MaxStateBytes:   8 << 20, // 8MB 状态预算，超出即落盘
		BlockRows:       2048,
		MaxCachedBlocks: 8,
		DistinctCap:     20000,
	}
}

func cmdCorrectness(args []string) {
	out := parseOutDir(args)
	mustMkdir(out)
	spec := data.DefaultSpec()
	// 参考实现是平方级，全矩阵只在 1.5 万行裁剪集上跑（含一个超大分区前缀）
	rows := data.Generate(data.Spec{
		SmallParts: 6, SmallPerPart: 1500,
		GiantParts: 1, GiantPerPart: 6000,
		TieRatio: spec.TieRatio, NullKeyRatio: spec.NullKeyRatio,
		NullValRatio: spec.NullValRatio, Merchants: 200, Seed: spec.Seed,
	})
	rep := bench.Correctness(rows, spillCfg())
	writeJSON(filepath.Join(out, "correctness.json"), rep)
	fmt.Printf("差分校验: %d 组, 通过 %d, 失败 %d, 耗时 %.2fms\n",
		rep.Cases, rep.Passed, rep.Failed, rep.DurationMS)
	if rep.Failed > 0 {
		fmt.Println("首个失败:", rep.FirstFailure)
		os.Exit(1)
	}

	// 边界语义数据集单独再跑一遍，强制全部走落盘路径
	edge := data.EdgeRows()
	edgeRep := bench.Correctness(edge,
		window.SpillConfig{MaxStateBytes: 1, BlockRows: 4, MaxCachedBlocks: 3, DistinctCap: 64})
	writeJSON(filepath.Join(out, "correctness_edge.json"), edgeRep)
	fmt.Printf("边界数据(强制落盘): %d 组, 通过 %d, 失败 %d\n",
		edgeRep.Cases, edgeRep.Passed, edgeRep.Failed)
	if edgeRep.Failed > 0 {
		os.Exit(1)
	}
}

func cmdBench(args []string) {
	out := parseOutDir(args)
	mustMkdir(out)
	kinds := window.AllAggKinds

	// 第一层：小数据集（10 分区 × 2 千行）三引擎对照，naive 可承受。
	// 窗口宽度只扫到 2000，避免 naive 中位数的 O(n·w²) 失控。
	smallSpec := data.Spec{SmallParts: 10, SmallPerPart: 2000, TieRatio: 0.35,
		NullKeyRatio: 0.02, NullValRatio: 0.05, Merchants: 400, Seed: 20261201}
	smallSpill := window.SpillConfig{
		MaxStateBytes: 1 << 20, BlockRows: 512, MaxCachedBlocks: 8, DistinctCap: 2000,
	}
	rowsSweep := bench.WindowSweep(smallSpec, window.Rows,
		[]int{10, 50, 200, 500, 1000, 2000}, true, true, smallSpill, kinds)
	rangeSweep := bench.WindowSweep(smallSpec, window.Range,
		[]int{10, 50, 200, 500, 1000, 2000}, true, false, smallSpill, kinds)

	// 第二层：百万行超大分区，只跑增量，验证大窗口下仍近似线性
	bigSpec := data.Spec{SmallParts: 0, GiantParts: 1, GiantPerPart: 1_000_000,
		TieRatio: 0.35, NullKeyRatio: 0.02, NullValRatio: 0.05, Merchants: 5000, Seed: 20261201}
	bigRowsSweep := bench.WindowSweep(bigSpec, window.Rows,
		[]int{1000, 10000, 100000}, false, false, window.SpillConfig{}, kinds)

	// 第三层：分区大小扫描，固定帧宽 1000；naive 只测到 2 万行
	partSweep := bench.PartitionSweep(
		[]int{2000, 5000, 10000, 20000, 50000, 100000, 250000, 1000000},
		1000, 20000, kinds)

	// 第四层：10 万行分区的内存预算扫描，展示落盘路由与驻留内存上界
	spillSweep, spillBase := bench.SpillSweep(100000,
		[]int64{64 << 10, 256 << 10, 1 << 20, 4 << 20, 16 << 20}, kinds)

	report := map[string]any{
		"generatedAt": time.Now().Format("2006-01-02 15:04:05"),
		"dataset":     data.DefaultSpec(),
		"series":      []bench.Series{rowsSweep, rangeSweep, bigRowsSweep, partSweep, spillSweep},
		"spillConfig": spillBase,
	}
	writeJSON(filepath.Join(out, "benchmark.json"), report)
	fmt.Println("基准曲线已写入", filepath.Join(out, "benchmark.json"))
}

func cmdTrace(args []string) {
	out := parseOutDir(args)
	mustMkdir(out)
	traces := bench.DemoTraces()
	writeJSON(filepath.Join(out, "traces.json"), traces)
	fmt.Println("动画轨迹已写入", filepath.Join(out, "traces.json"),
		"共", len(traces), "条")
}

func cmdServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", ":8080", "监听地址")
	dir := fs.String("dir", "webdata", "JSON 数据目录")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	web.Register(mux, *dir)
	fmt.Printf("可视化页面: http://localhost%s （数据目录 %s）\n", *addr, *dir)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func runAll(dir string) {
	mustMkdir(dir)
	cmdCorrectness([]string{"-out", dir})
	cmdBench([]string{"-out", dir})
	cmdTrace([]string{"-out", dir})
	fmt.Println("全部完成，运行: windowbench serve -dir", dir)
}

func mustMkdir(dir string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
}

func writeJSON(path string, v any) {
	f, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Fatal(err)
	}
}
