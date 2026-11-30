package window

import (
	"sort"
)

// ordered 是一个分区按排序规格排好序后的形态。
// rows 为排序后的物理行；nullCount 个 NULL 键的行连续位于分区一端。
type ordered struct {
	partID    int64
	rows      []Row
	nullCount int
	nullFirst bool
	desc      bool
}

// sortPartition 对单个分区做稳定排序：先按排序键（NULL 按 NullOrdering），
// 键相同（对等行）保持输入相对顺序。
func sortPartition(part []Row, spec OrderSpec) ordered {
	sorted := make([]Row, len(part))
	copy(sorted, part)
	nullFirst := spec.Nulls == NullsFirst
	less := func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.OrderKey == nil || b.OrderKey == nil {
			if a.OrderKey == nil && b.OrderKey == nil {
				return false // 稳定排序保持原序
			}
			return (a.OrderKey == nil) == nullFirst
		}
		if *a.OrderKey != *b.OrderKey {
			if spec.Desc {
				return *a.OrderKey > *b.OrderKey
			}
			return *a.OrderKey < *b.OrderKey
		}
		return false
	}
	sort.SliceStable(sorted, less)

	nc := 0
	for _, r := range sorted {
		if r.OrderKey == nil {
			nc++
		}
	}
	return ordered{rows: sorted, nullCount: nc, nullFirst: nullFirst, desc: spec.Desc}
}

// nonNullRange 返回非空键行在排序数组中的下标区间 [lo, hi)。
func (o ordered) nonNullRange() (int, int) {
	n := len(o.rows)
	if o.nullFirst {
		return o.nullCount, n
	}
	return 0, n - o.nullCount
}

// ascKey 返回第 i 行的“升序视角”键。
// DESC 时对键取负，使二分逻辑与排序方向解耦；调用前须保证 OrderKey 非 nil。
func (o ordered) ascKey(i int) float64 {
	k := *o.rows[i].OrderKey
	if o.desc {
		return -k
	}
	return k
}

// ResolveFrame 计算排序后第 i 行的帧，返回半开区间 [lo, hi)。
// 边界完全按 SQL 标准的 ROWS / RANGE 帧语义：
//   - ROWS：按物理行，CURRENT ROW 就是当前行；
//   - RANGE：CURRENT ROW 覆盖与当前行同键的整个对等组，偏移按值二分；
//   - NULL 键的行各自成组，非 UNBOUNDED 帧只覆盖 NULL 对等组自身。
func ResolveFrame(o ordered, fs FrameSpec, i int) (lo, hi int) {
	if fs.Mode == Rows {
		lo = resolveRowsBound(o, fs.Start, i, true)
		hi = resolveRowsBound(o, fs.End, i, false)
	} else {
		lo = resolveRangeBound(o, fs.Start, i, true)
		hi = resolveRangeBound(o, fs.End, i, false)
	}
	n := len(o.rows)
	if lo < 0 {
		lo = 0
	}
	if hi > n {
		hi = n
	}
	// 起点越界到分区右侧（如 5 FOLLOWING 起算的帧）：标准语义为空帧，
	// 不能先把 lo 夹到 0 否则会错误覆盖整个分区。
	if lo > n {
		return n, n
	}
	// 合法帧再做夹断；lo>hi 时归一化为空帧
	if hi < lo {
		hi = lo
	}
	return lo, hi
}

// resolveRowsBound 解析 ROWS 帧的一条边界。
// 标准里 ROWS 边界是闭区间行下标，而引擎统一用半开 [lo,hi) 输出：
// 起点返回闭端点本身，终点返回闭端点 +1。
func resolveRowsBound(o ordered, b Bound, i int, isStart bool) int {
	n := len(o.rows)
	switch b.Kind {
	case UnboundedPreceding:
		return 0
	case UnboundedFollowing:
		return n
	case CurrentRow:
		if isStart {
			return i
		}
		return i + 1
	case OffsetPreceding:
		return i - b.RowOffset
	case OffsetFollowing:
		if isStart {
			return i + b.RowOffset
		}
		return i + b.RowOffset + 1
	}
	if isStart {
		return 0
	}
	return n
}

// resolveRangeBound 解析 RANGE 帧的一条边界，返回分区下标。
func resolveRangeBound(o ordered, b Bound, i int, isStart bool) int {
	n := len(o.rows)
	switch b.Kind {
	case UnboundedPreceding:
		return 0
	case UnboundedFollowing:
		return n
	}

	// 当前行键为 NULL：NULL 与任何值都不可比较，
	// 非 UNBOUNDED 边界只覆盖 NULL 对等组自身。
	if o.rows[i].OrderKey == nil {
		lo, hi := o.nullPeerRange(i)
		if isStart {
			return lo
		}
		return hi
	}

	nnLo, nnHi := o.nonNullRange()
	switch b.Kind {
	case CurrentRow:
		lo, hi := o.peerRange(i, nnLo, nnHi)
		if isStart {
			return lo
		}
		return hi
	case OffsetPreceding:
		target := o.ascKey(i) - b.ValOffset
		// 起点：第一个 ascKey >= target 的位置（在整个非空键区间上二分）
		return nnLo + sort.Search(nnHi-nnLo, func(j int) bool {
			return o.ascKey(nnLo+j) >= target
		})
	case OffsetFollowing:
		target := o.ascKey(i) + b.ValOffset
		// 终点：第一个 ascKey > target 的位置
		return nnLo + sort.Search(nnHi-nnLo, func(j int) bool {
			return o.ascKey(nnLo+j) > target
		})
	}
	if isStart {
		return 0
	}
	return n
}

// peerRange 返回第 i 行（非空键）的对等组 [lo, hi)，
// 并把搜索限制在非空键区间内。
func (o ordered) peerRange(i, nnLo, nnHi int) (int, int) {
	k := o.ascKey(i)
	lo := nnLo + sort.Search(i-nnLo+1, func(j int) bool {
		return o.ascKey(nnLo+j) >= k
	})
	hi := lo + sort.Search(nnHi-lo, func(j int) bool {
		return o.ascKey(lo+j) > k
	})
	return lo, hi
}

// nullPeerRange 返回 NULL 键行所在对等组的 [lo, hi)。
func (o ordered) nullPeerRange(i int) (int, int) {
	if o.nullFirst {
		return 0, o.nullCount
	}
	n := len(o.rows)
	return n - o.nullCount, n
}
