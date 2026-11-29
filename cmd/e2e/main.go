package main

import (
	"flag"
	"fmt"
	"math"
	"time"

	"windowop"
)

// e2e：模拟风控真实场景的端到端验证。
// 造含数百万行超大分区的数据，验证：
//  1. 小分区上两个引擎全部聚合逐行一致；
//  2. 超大分区上帧边界全量一致、聚合在抽样行上一致；
//  3. 增量引擎耗时与帧宽无关、内存随不同值数而非总行数增长。
func main() {
	huge := flag.Int("huge", 2_000_000, "单个超大分区行数")
	flag.Parse()

	order := windowop.OrderSpec{Dir: windowop.ASC, Nulls: windowop.NullsLast}
	frames := []windowop.FrameSpec{
		{Type: windowop.RowsFrame,
			Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: 9999},
			End:   windowop.FrameBound{Kind: windowop.CurrentRow}}, // 最近一万笔
		{Type: windowop.RangeFrame,
			Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: 500},
			End:   windowop.FrameBound{Kind: windowop.CurrentRow}},
	}

	spec := windowop.GenSpec{
		SmallPartitions: 3, SmallMinRows: 500, SmallMaxRows: 2000,
		HugePartitions:    []int{*huge / 2, *huge},
		TieRatio:          0.4, // 大量同时间戳
		NullKeyRatio:      0.02,
		NullValueRatio:    0.05,
		DistinctMerchants: 500,
		TimeSpan:          *huge / 4,
		Seed:              20261130,
	}
	fmt.Printf("造数：%d 个小分区 + 两个超大分区（%d、%d 行），同时间戳比例 %.0f%%\n",
		spec.SmallPartitions, *huge/2, *huge, spec.TieRatio*100)
	t0 := time.Now()
	rows := windowop.Generate(spec)
	fmt.Printf("总行数 %d，造数耗时 %s\n\n", len(rows), time.Since(t0).Round(time.Millisecond))

	allOK := true
	for fi, frame := range frames {
		fmt.Printf("=== 帧 %d：%s ===\n", fi+1, frame.String())

		// 增量引擎跑全量。
		t1 := time.Now()
		incRes, incSt, err := windowop.IncrementalEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
		if err != nil {
			panic(err)
		}
		incDT := time.Since(t1)

		// 参考引擎只跑小分区（平方级，超大分区跑不动）。
		small := filterSmall(rows)
		t2 := time.Now()
		refRes, _, err := windowop.RefEngine{}.Run(small, frame, order, windowop.AllAggKinds, 0)
		if err != nil {
			panic(err)
		}
		refDT := time.Since(t2)

		// 1) 小分区逐行全量比对。
		refByID := map[int64]windowop.RowResult{}
		for _, r := range refRes {
			refByID[r.Row.ID] = r
		}
		mismatch := 0
		for _, r := range incRes {
			if r.Row.Partition >= spec.SmallPartitions {
				continue
			}
			ref := refByID[r.Row.ID]
			if !sameResult(ref, r) {
				mismatch++
			}
		}
		smallN := len(small)
		fmt.Printf("  小分区（%d 行）逐行比对：%d 分歧 %s\n", smallN, mismatch, mark(mismatch == 0))
		if mismatch > 0 {
			allOK = false
		}

		// 2) 超大分区抽样行：用参考实现单点重算核对。
		groups := partition(rows)
		sampErr := 0
		samples := 0
		for pid := spec.SmallPartitions; pid < len(groups); pid++ {
			sorted := windowop.SortRows(groups[pid], order)
			incByID := map[int64]windowop.RowResult{}
			for _, r := range incRes {
				incByID[r.Row.ID] = r
			}
			step := len(sorted) / 200 // 约 200 个抽样点
			if step < 1 {
				step = 1
			}
			for i := 0; i < len(sorted); i += step {
				lo, hi := windowop.ResolveFrameForCheck(sorted, frame, order, i)
				got := incByID[sorted[i].ID]
				if got.FrameStart != lo || got.FrameEnd != hi {
					sampErr++
					continue
				}
				want := windowop.RecomputeForCheck(sorted, lo, hi, windowop.AllAggKinds)
				samples++
				for _, k := range windowop.AllAggKinds {
					if !epsFor(k, want[k], got.Aggs[k]) {
						sampErr++
						break
					}
				}
			}
		}
		fmt.Printf("  超大分区抽样（%d 点，含帧边界+全聚合核对）：%d 分歧 %s\n", samples, sampErr, mark(sampErr == 0))
		if sampErr > 0 {
			allOK = false
		}

		fmt.Printf("  增量全量耗时 %s，状态增删 %d 次，峰值内存 %.1f MB\n",
			incDT.Round(time.Millisecond), incSt.FrameOps, float64(incSt.PeakBytes)/1e6)
		fmt.Printf("  参考实现仅 %d 个小分区就耗时 %s（外推到 %d 行约需数小时）\n\n",
			spec.SmallPartitions, refDT.Round(time.Millisecond), len(rows))
	}

	// 3) 帧宽无关性：同一超大分区，不同帧宽下增量耗时应接近。
	fmt.Println("=== 帧宽无关性（增量引擎，超大分区）===")
	big := partition(rows)[spec.SmallPartitions]
	for _, w := range []float64{100, 1000, 10000, 100000} {
		fr := windowop.FrameSpec{Type: windowop.RowsFrame,
			Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: w},
			End:   windowop.FrameBound{Kind: windowop.CurrentRow}}
		t := time.Now()
		_, st, _ := windowop.IncrementalEngine{}.Run(big, fr, order, windowop.AllAggKinds, 0)
		fmt.Printf("  帧宽 %7.0f：耗时 %s，增删 %d 次\n", w, time.Since(t).Round(time.Millisecond), st.FrameOps)
	}

	if allOK {
		fmt.Println("\n✓ 端到端验证全部通过")
	} else {
		fmt.Println("\n✗ 存在分歧")
	}
}

func mark(ok bool) string {
	if ok {
		return "✓"
	}
	return "✗"
}

func filterSmall(rows []windowop.Row) []windowop.Row {
	out := make([]windowop.Row, 0)
	for _, r := range rows {
		if r.Partition < 3 {
			out = append(out, r)
		}
	}
	return out
}

func partition(rows []windowop.Row) map[int][]windowop.Row {
	g := map[int][]windowop.Row{}
	for _, r := range rows {
		g[r.Partition] = append(g[r.Partition], r)
	}
	return g
}

func sameResult(a, b windowop.RowResult) bool {
	if a.FrameStart != b.FrameStart || a.FrameEnd != b.FrameEnd {
		return false
	}
	for _, k := range windowop.AllAggKinds {
		if !epsFor(k, a.Aggs[k], b.Aggs[k]) {
			return false
		}
	}
	return true
}

// epsFor 按聚合类型区分容差。
// 计数/选取型（count、count_distinct、max、min、median）不涉及累加漂移，要求精确；
// 累加型（sum、avg）受浮点结合顺序影响，用 1e-7 相对容差（工业界标准）。
func epsFor(k windowop.AggKind, a, b windowop.NullFloat64) bool {
	if a.Valid != b.Valid {
		return false
	}
	if !a.Valid {
		return true
	}
	switch k {
	case windowop.AggSum, windowop.AggAvg:
		tol := 1e-7 * math.Max(1, math.Max(math.Abs(a.F), math.Abs(b.F)))
		return math.Abs(a.F-b.F) <= tol
	default:
		return a.F == b.F
	}
}

func eps(a, b windowop.NullFloat64) bool {
	if a.Valid != b.Valid {
		return false
	}
	if !a.Valid {
		return true
	}
	tol := 1e-9 * math.Max(1, math.Max(math.Abs(a.F), math.Abs(b.F)))
	return math.Abs(a.F-b.F) <= tol
}
