package windowop

import "testing"

// 增量引擎的状态增删总量必须只随分区行数线性增长，与帧宽无关。
func TestFrameOpsLinearInPartitionSize(t *testing.T) {
	order := OrderSpec{ASC, NullsLast}
	frames := []FrameSpec{
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 50}, FrameBound{Kind: Following, Offset: 50}},
		{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 500}, FrameBound{Kind: Following, Offset: 500}},
	}
	sizes := []int{1_000, 4_000, 16_000, 64_000}
	for _, frame := range frames {
		var prevOps int64
		var prevN int
		for _, n := range sizes {
			spec := GenSpec{
				SmallPartitions: 1, SmallMinRows: n, SmallMaxRows: n,
				TieRatio: 0.3, NullKeyRatio: 0.02, NullValueRatio: 0.05,
				DistinctMerchants: 50, TimeSpan: n / 2, Seed: int64(n),
			}
			rows := Generate(spec)
			_, stats, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
			if err != nil {
				t.Fatal(err)
			}
			if prevN > 0 {
				got := float64(stats.FrameOps) / float64(prevOps)
				want := float64(n) / float64(prevN)
				// 4 倍数据，ops 增长不应超过 5 倍（留排序与空帧的余量）。
				if got > want*1.25 {
					t.Fatalf("%s %s: ops super-linear, n %d→%d ops %d→%d (ratio %.2f vs %.2f)",
						frame.Type, frame.Start.Kind, prevN, n, prevOps, stats.FrameOps, got, want)
				}
			}
			// 绝对上界：每个位置 add/remove 各至多一次，再留空帧间隙的常数余量。
			if stats.FrameOps > int64(n)*4 {
				t.Fatalf("%s: FrameOps %d exceeds 4n=%d bound", frame.Type, stats.FrameOps, n*4)
			}
			prevOps, prevN = stats.FrameOps, n
		}
	}
}

// 内存预算触发降级：分段树放不下时，MIN/MAX 走单调队列（仍精确），
// MEDIAN 走分块摘要（近似），引擎返回降级标记且不超出预算。
func TestMemoryBudgetDegradation(t *testing.T) {
	spec := GenSpec{
		SmallPartitions: 1, SmallMinRows: 20_000, SmallMaxRows: 20_000,
		TieRatio: 0.2, NullKeyRatio: 0.01, NullValueRatio: 0.03,
		DistinctMerchants: 300, TimeSpan: 5_000, Seed: 31337,
	}
	rows := Generate(spec)
	order := OrderSpec{ASC, NullsLast}
	frame := FrameSpec{RowsFrame, FrameBound{Kind: Preceding, Offset: 2000}, FrameBound{Kind: Following, Offset: 2000}}

	_, exactStats, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
	if err != nil {
		t.Fatal(err)
	}
	if exactStats.Mode != "exact (incremental)" {
		t.Fatalf("unexpected mode without budget: %s", exactStats.Mode)
	}

	// 远低于分段树实际占用的预算，强制走降级结构（预算语义：分段树内存阈值）。
	budget := exactStats.PeakBytes / 8
	deg, degStats, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, budget)
	if err != nil {
		t.Fatal(err)
	}
	if degStats.Mode == "exact (incremental)" {
		t.Fatal("expected bounded-memory mode under tight budget")
	}
	// 降级后峰值应显著低于精确模式（分段树 O(D) 被有界结构替换）。
	if degStats.PeakBytes >= exactStats.PeakBytes {
		t.Fatalf("degraded peak %d not below exact peak %d", degStats.PeakBytes, exactStats.PeakBytes)
	}
	foundApprox := false
	for _, k := range degStats.ApproxAggs {
		if k == AggMedian {
			foundApprox = true
		}
	}
	if !foundApprox {
		t.Fatal("median should be reported as approximate")
	}

	// 可减聚合与 MIN/MAX（单调队列精确）必须仍与参考实现逐行一致。
	ref, _, _ := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
	exactAggs := []AggKind{AggSum, AggCount, AggAvg, AggCountDistinct, AggMax, AggMin}
	for i := range ref {
		for _, k := range exactAggs {
			if !nearlyEqual(ref[i].Aggs[k], deg[i].Aggs[k]) {
				t.Fatalf("degraded exact agg %s diverged at row %d: ref=%v deg=%v",
					k, i, ref[i].Aggs[k], deg[i].Aggs[k])
			}
		}
		if ref[i].FrameStart != deg[i].FrameStart || ref[i].FrameEnd != deg[i].FrameEnd {
			t.Fatalf("bounds diverged at row %d", i)
		}
	}

	// 近似中位数误差应在合理范围内（分块摘要的误差窗口 ≤ blockSize 行）。
	var maxRel float64
	for i := range ref {
		a, b := ref[i].Aggs[AggMedian], deg[i].Aggs[AggMedian]
		if !a.Valid {
			continue
		}
		rel := absFloat(a.F-b.F) / mathMax(1, absFloat(a.F))
		if rel > maxRel {
			maxRel = rel
		}
	}
	if maxRel > 0.1 {
		t.Fatalf("approx median max relative error %.3f exceeds 10%%", maxRel)
	}
	t.Logf("exact peak=%d B, degraded peak=%d B, approx median max rel err=%.4f",
		exactStats.PeakBytes, degStats.PeakBytes, maxRel)
}

func absFloat(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
