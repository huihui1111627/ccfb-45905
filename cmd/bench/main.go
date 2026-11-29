package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"windowop/bench"
)

// bench：跑性能扫描、帧宽扫描、内存扫描，输出 JSON 报告并打印人类可读摘要。
func main() {
	out := flag.String("out", "bench-report.json", "JSON 报告输出路径")
	flag.Parse()

	fmt.Println("== 正确性矩阵 ==")
	cases, allMatched := bench.Verify()
	fail := 0
	for _, c := range cases {
		if !c.Matched {
			fail++
		}
	}
	fmt.Printf("  %d 用例，%d 失败\n", len(cases), fail)
	if !allMatched {
		fmt.Fprintln(os.Stderr, "正确性未通过，拒绝出性能报告")
		os.Exit(1)
	}

	fmt.Println("== 分区大小扫描（固定帧宽 2001 行）==")
	timing := bench.TimingSweep()
	fmt.Printf("  %8s | %12s | %12s | %8s | %14s\n", "N", "ref(ms)", "inc(ms)", "加速比", "inc状态峰值")
	for _, p := range timing {
		fmt.Printf("  %8d | %12.2f | %12.2f | %7.1fx | %12d B\n",
			p.N, p.RefElapsedMS, p.IncElapsedMS, p.Speedup, p.IncPeakBytes)
	}

	fmt.Println("== 帧宽扫描（固定 40000 行分区）==")
	win := bench.WindowSweep(40_000)
	fmt.Printf("  %8s | %12s | %12s | %8s\n", "帧宽", "ref(ms)", "inc(ms)", "加速比")
	for _, p := range win {
		fmt.Printf("  %8d | %12.2f | %12.2f | %7.1fx\n",
			p.FrameRows, p.RefMS, p.IncMS, p.Speedup)
	}

	fmt.Println("== 内存扫描（精确 vs 预算降级）==")
	mem := bench.MemorySweep()
	fmt.Printf("  %8s | %14s | %14s | 中位数相对误差\n", "N", "精确峰值", "降级峰值")
	for _, p := range mem {
		fmt.Printf("  %8d | %12d B | %12d B | %.4f\n",
			p.N, p.ExactPeakBytes, p.BoundedPeakBytes, p.MedianRelErr)
	}

	report := bench.Report{
		GeneratedAt: time.Now().Format(time.RFC3339), GoVersion: runtime.Version(),
		Correctness: cases, Timing: timing, WindowSweep: win, Memory: mem,
	}
	if err := bench.WriteReport(*out, report); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Println("\n报告已写入", *out)
}
