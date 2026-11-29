package windowop

import (
	"sort"
	"time"
)

// 分区公共处理：按 Partition 分组，组内按窗口 ORDER BY 稳定排序。
func partitionAndSort(rows []Row, o OrderSpec) map[int][]Row {
	groups := make(map[int][]Row)
	for _, r := range rows {
		groups[r.Partition] = append(groups[r.Partition], r)
	}
	for p := range groups {
		groups[p] = SortRows(groups[p], o)
	}
	return groups
}

func orderedPartitions(groups map[int][]Row) []int {
	ids := make([]int, 0, len(groups))
	for p := range groups {
		ids = append(ids, p)
	}
	sort.Ints(ids)
	return ids
}

// 结果按输入顺序返回。
func restoreOrder(rows []Row, per map[int64]RowResult) []RowResult {
	out := make([]RowResult, len(rows))
	for i, r := range rows {
		out[i] = per[r.ID]
	}
	return out
}

// RefEngine 参考实现：每一行独立二分解析帧边界，并对帧内全量重算所有聚合。
// 复杂度 O(分区行数 × 平均帧大小)，即平方级，模拟现有引擎"每行重算整个窗口"的行为。
type RefEngine struct{}

func (RefEngine) Name() string { return "ref-recompute" }

func (RefEngine) Run(rows []Row, frame FrameSpec, order OrderSpec, aggs []AggKind, _ int64) ([]RowResult, EngineStats, error) {
	if err := ValidateFrame(frame); err != nil {
		return nil, EngineStats{}, err
	}
	start := time.Now()
	need := make(map[AggKind]bool, len(aggs))
	for _, a := range aggs {
		need[a] = true
	}
	groups := partitionAndSort(rows, order)
	out := make(map[int64]RowResult, len(rows))
	var frameOps int64
	for _, pid := range orderedPartitions(groups) {
		sorted := groups[pid]
		keyLo, keyHi := keyRegion(sorted, order) // 每分区只算一次，避免 O(n²)
		for i := range sorted {
			lo, hi := resolveFrameRefIn(sorted, frame, order, i, keyLo, keyHi)
			if lo >= 0 {
				frameOps += int64(hi - lo + 1)
			}
			out[sorted[i].ID] = RowResult{
				Row:        sorted[i],
				FrameStart: lo,
				FrameEnd:   hi,
				Aggs:       recomputeAggs(sorted, lo, hi, need),
			}
		}
	}
	return restoreOrder(rows, out), EngineStats{
		Mode:      "exact (full recompute per row)",
		FrameOps:  frameOps,
		PeakBytes: 0, // 参考实现的临时聚合不构成常驻状态
		Elapsed:   time.Since(start).Nanoseconds(),
	}, nil
}

// IncrementalEngine 增量实现。
//
// 两层架构，各自独立可验证：
//  1. 帧解析：每行二分求目标帧 [tLo,tHi]，O(log n)，与参考实现走两套独立
//     编码的解析代码，逐行结果互相校验；
//  2. 状态维护：聚合状态始终等于 sorted[lo..hi]，按相邻两帧的集合对称差增删。
//     每个位置在一次分区扫描中 add/remove 各至多一次，状态增删总量 O(n)。
//
// 线性的来源是状态增删次数而非帧解析：可减聚合每次 O(1) → 整体 O(n log n)；
// 不可减聚合走分段树每次 O(log D) → 整体 O(n log D)，均与帧大小无关。
type IncrementalEngine struct{}

func (IncrementalEngine) Name() string { return "incremental" }

func (IncrementalEngine) Run(rows []Row, frame FrameSpec, order OrderSpec, aggs []AggKind, memBudget int64) ([]RowResult, EngineStats, error) {
	if err := ValidateFrame(frame); err != nil {
		return nil, EngineStats{}, err
	}
	start := time.Now()
	need := make(map[AggKind]bool, len(aggs))
	for _, a := range aggs {
		need[a] = true
	}
	groups := partitionAndSort(rows, order)
	out := make(map[int64]RowResult, len(rows))

	stats := EngineStats{Mode: "exact (incremental)"}
	var peak int64
	var frameOps int64

	for _, pid := range orderedPartitions(groups) {
		sorted := groups[pid]
		n := len(sorted)
		st := newStateSet(need, sorted, n, memBudget)
		if st.approx {
			stats.Mode = "bounded-memory (segment tree over budget)"
			for _, k := range []AggKind{AggMax, AggMin, AggMedian} {
				if need[k] {
					stats.ApproxAggs = append(stats.ApproxAggs, k)
				}
			}
		}

		// 状态不变量：状态恰好等于位置集合 [lo, hi]（空状态时 lo>hi）。
		lo, hi := 1, 0
		keyLo, keyHi := keyRegion(sorted, order) // 每分区只算一次，避免 O(n²)
		for i := 0; i < n; i++ {
			tLo, tHi := resolveFrameLinearIn(sorted, frame, order, i, keyLo, keyHi)
			empty := tLo < 0 // 解析器空帧统一哨兵 (-1,-1)

			// 目标区间规范化：空帧用 [n, n-1] 表示，使下面的差集数学统一成立。
			gLo, gHi := tLo, tHi
			if empty {
				gLo, gHi = n, n-1
			}

			// 旧状态 \ 目标：分左右两段移除。
			for p := lo; p <= hi && p < gLo; p++ {
				st.remove(sorted[p], p)
				frameOps++
			}
			for p := max(lo, gHi+1); p <= hi; p++ {
				st.remove(sorted[p], p)
				frameOps++
			}
			// 目标 \ 旧状态：分左右两段加入。
			for p := gLo; p < lo && p <= gHi; p++ {
				st.add(sorted[p], p)
				frameOps++
			}
			for p := max(gLo, hi+1); p <= gHi; p++ {
				st.add(sorted[p], p)
				frameOps++
			}
			lo, hi = gLo, gHi

			if b := st.peakBytes(); b > peak {
				peak = b
			}
			outLo, outHi := tLo, tHi
			if empty {
				outLo, outHi = -1, -1
			}
			out[sorted[i].ID] = RowResult{
				Row:        sorted[i],
				FrameStart: outLo,
				FrameEnd:   outHi,
				Aggs:       st.results(),
			}
		}
	}
	stats.PeakBytes = peak
	stats.FrameOps = frameOps
	stats.Elapsed = time.Since(start).Nanoseconds()
	return restoreOrder(rows, out), stats, nil
}
