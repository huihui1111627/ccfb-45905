package main

import (
	"flag"
	"fmt"
	"os"

	"windowop/bench"
)

// verify：穷举帧模板 × 排序定义 × 随机种子的正确性矩阵，
// 两个引擎所有聚合逐行对照，输出通过/失败汇总。
func main() {
	jsonOut := flag.String("json", "", "可选：把逐用例结果写入该 JSON 文件")
	flag.Parse()

	cases, allMatched := bench.Verify()
	fail := 0
	for _, c := range cases {
		if !c.Matched {
			fail++
			fmt.Printf("FAIL %s | %s | seed=%d | %s\n", c.Frame, c.Order, c.Seed, c.Mismatch)
		}
	}
	fmt.Printf("\n正确性矩阵：%d 个用例，%d 通过，%d 失败\n", len(cases), len(cases)-fail, fail)
	if !allMatched {
		os.Exit(1)
	}
	if *jsonOut != "" {
		if err := bench.WriteCases(*jsonOut, cases); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Println("逐用例结果已写入", *jsonOut)
	}
}
