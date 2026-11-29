package windowop

import (
	"errors"
	"fmt"
	"math"
)

// ValidateFrame 按 SQL 标准校验帧定义的合法性。
func ValidateFrame(f FrameSpec) error {
	// 偏移量基本约束。
	for _, b := range []FrameBound{f.Start, f.End} {
		switch b.Kind {
		case Preceding, Following:
			if math.IsNaN(b.Offset) || b.Offset < 0 {
				return fmt.Errorf("frame offset must be non-negative, got %v", b.Offset)
			}
			if f.Type == RowsFrame && b.Offset != math.Trunc(b.Offset) {
				return fmt.Errorf("ROWS frame offset must be an integer, got %v", b.Offset)
			}
		}
	}
	if f.Start.Kind == UnboundedFollowing {
		return errors.New("frame start cannot be UNBOUNDED FOLLOWING")
	}
	if f.End.Kind == UnboundedPreceding {
		return errors.New("frame end cannot be UNBOUNDED PRECEDING")
	}

	// 起止边界的相对顺序（SQL:2011 帧合法性规则）。
	// rank: 越小越靠近分区头。
	rank := func(b FrameBound, isStart bool) (float64, error) {
		switch b.Kind {
		case UnboundedPreceding:
			return math.Inf(-1), nil
		case Preceding:
			return -b.Offset, nil
		case CurrentRow:
			return 0, nil
		case Following:
			return b.Offset, nil
		case UnboundedFollowing:
			return math.Inf(1), nil
		}
		_ = isStart
		return 0, errors.New("unknown bound kind")
	}
	rs, err := rank(f.Start, true)
	if err != nil {
		return err
	}
	re, err := rank(f.End, false)
	if err != nil {
		return err
	}
	if rs > re {
		return fmt.Errorf("invalid frame: start %s is after end %s", f.Start.Kind, f.End.Kind)
	}
	return nil
}

// sortRows 返回稳定排序后的行（NULL 按 OrderSpec 处理，同值行按原始 ID 排序，
// 保证 ROWS 帧在同值行上的次序确定、可复现）。
func SortRows(rows []Row, o OrderSpec) []Row {
	out := make([]Row, len(rows))
	copy(out, rows)
	less := func(a, b Row) int {
		if a.KeyNull || b.KeyNull {
			switch {
			case a.KeyNull && b.KeyNull:
				return cmpInt64(a.ID, b.ID)
			case a.KeyNull:
				if o.Nulls == NullsFirst {
					return -1
				}
				return 1
			default:
				if o.Nulls == NullsFirst {
					return 1
				}
				return -1
			}
		}
		if a.OrderKey != b.OrderKey {
			if o.Dir == ASC {
				return cmpFloat(a.OrderKey, b.OrderKey)
			}
			return cmpFloat(b.OrderKey, a.OrderKey)
		}
		return cmpInt64(a.ID, b.ID)
	}
	// 插入排序对近乎有序的时间序列更快，但这里统一用归并排序保证 O(n log n) 上界。
	mergeSort(out, less)
	return out
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func mergeSort(s []Row, less func(a, b Row) int) {
	if len(s) < 2 {
		return
	}
	mid := len(s) / 2
	mergeSort(s[:mid], less)
	mergeSort(s[mid:], less)
	buf := make([]Row, len(s))
	mergeRows(buf, s[:mid], s[mid:], less)
}

func mergeRows(buf, left, right []Row, less func(a, b Row) int) {
	i, j, k := 0, 0, 0
	for i < len(left) && j < len(right) {
		if less(left[i], right[j]) <= 0 {
			buf[k] = left[i]
			i++
		} else {
			buf[k] = right[j]
			j++
		}
		k++
	}
	for i < len(left) {
		buf[k] = left[i]
		i++
		k++
	}
	for j < len(right) {
		buf[k] = right[j]
		j++
		k++
	}
	copy(append(left, right...)[:k], buf[:k])
}

// nullRegion 返回排序后空值键占据的区间 [0, nullEnd) 或 [nullStart, n)。
func nullRegion(sorted []Row, o OrderSpec) (nullStart, nullEnd int) {
	n := len(sorted)
	if n == 0 {
		return 0, 0
	}
	if o.Nulls == NullsFirst {
		e := 0
		for e < n && sorted[e].KeyNull {
			e++
		}
		return 0, e
	}
	s := n
	for s > 0 && sorted[s-1].KeyNull {
		s--
	}
	return s, n
}

// resolveFrameRef 参考实现的帧边界解析（独立二分实现，用于和增量引擎的单调指针交叉验证）。
// 返回排序后位置的闭区间 [lo, hi]；空帧返回 (-1, -1)。
func resolveFrameRef(sorted []Row, f FrameSpec, o OrderSpec, i int) (lo, hi int) {
	n := len(sorted)
	if f.Type == RowsFrame {
		return resolveRowsFrame(n, f, i)
	}
	return resolveRangeFrame(sorted, f, o, i)
}

// resolveFrameRefIn 使用预计算非空键区间的版本，避免逐行 O(n) 重算。
func resolveFrameRefIn(sorted []Row, f FrameSpec, o OrderSpec, i, keyLo, keyHi int) (lo, hi int) {
	n := len(sorted)
	if f.Type == RowsFrame {
		return resolveRowsFrame(n, f, i)
	}
	return resolveRangeFrameIn(sorted, f, o, i, keyLo, keyHi)
}

// ResolveFrameForCheck 导出帧边界解析，供外部端到端测试单点核对。
func ResolveFrameForCheck(sorted []Row, f FrameSpec, o OrderSpec, i int) (lo, hi int) {
	return resolveFrameRef(sorted, f, o, i)
}

func resolveRowsFrame(n int, f FrameSpec, i int) (lo, hi int) {
	lo, hi = 0, n-1
	switch f.Start.Kind {
	case UnboundedPreceding:
		lo = 0
	case Preceding:
		lo = i - int(f.Start.Offset)
		if lo < 0 {
			lo = 0
		}
	case CurrentRow:
		lo = i
	case Following:
		lo = i + int(f.Start.Offset)
	}
	switch f.End.Kind {
	case UnboundedFollowing:
		hi = n - 1
	case Following:
		hi = i + int(f.End.Offset)
		if hi > n-1 {
			hi = n - 1
		}
	case CurrentRow:
		hi = i
	case Preceding:
		hi = i - int(f.End.Offset) - 1
	case UnboundedPreceding:
		hi = -1
	}
	if lo > hi || lo >= n || hi < 0 {
		return -1, -1
	}
	return lo, hi
}

// keyIndex 在排序后的非空键闭区间 [lo, hi] 上做方向感知的二分查找。
type keyIndex struct {
	sorted []Row
	lo, hi int // 非空键闭区间
	dir    Direction
}

// lowerStart 返回满足帧起点条件的第一个位置（找不到时返回 hi+1）：
//
//	ASC：第一个 key >= x
//	DESC：第一个 key <= x
func (k keyIndex) lowerStart(x float64) int {
	l, r := k.lo, k.hi+1
	if k.dir == ASC {
		for l < r {
			m := l + (r-l)/2
			if k.sorted[m].OrderKey < x {
				l = m + 1
			} else {
				r = m
			}
		}
	} else {
		for l < r {
			m := l + (r-l)/2
			if k.sorted[m].OrderKey > x {
				l = m + 1
			} else {
				r = m
			}
		}
	}
	return l
}

// upperEnd 返回满足帧终点条件的最后一个位置（找不到时返回 lo-1）：
//
//	ASC：最后一个 key <= x
//	DESC：最后一个 key >= x
func (k keyIndex) upperEnd(x float64) int {
	l, r := k.lo-1, k.hi
	if k.dir == ASC {
		for l < r {
			m := r - (r-l)/2
			if k.sorted[m].OrderKey <= x {
				l = m
			} else {
				r = m - 1
			}
		}
	} else {
		for l < r {
			m := r - (r-l)/2
			if k.sorted[m].OrderKey >= x {
				l = m
			} else {
				r = m - 1
			}
		}
	}
	return l
}

// keyRegion 返回排序后非空排序键占据的闭区间。一次分区扫描只需计算一次，
// 避免逐行重复 O(n) 扫描导致整体退化为 O(n²)。
func keyRegion(sorted []Row, o OrderSpec) (keyLo, keyHi int) {
	n := len(sorted)
	if n == 0 {
		return 0, -1
	}
	ns, ne := nullRegion(sorted, o)
	if o.Nulls == NullsFirst {
		return ne, n - 1 // NULL 在 [0, ne)
	}
	return 0, ns - 1 // NULL 在 [ns, n)
}

// resolveFrameLinear 增量引擎专用的独立帧解析入口。
// ROWS 与参考实现共用位置公式（无状态数学，不存在分歧空间）；
// RANGE 用独立编码的二分查找（参考实现的 keyIndex 是另一套代码），
// 两套实现逐行比对即交叉验证，复杂度均为 O(log n)。
func resolveFrameLinear(sorted []Row, f FrameSpec, o OrderSpec, i int) (lo, hi int) {
	keyLo, keyHi := keyRegion(sorted, o)
	return resolveFrameLinearIn(sorted, f, o, i, keyLo, keyHi)
}

// resolveFrameLinearIn 使用调用方预计算的非空键区间，避免逐行 O(n) 重算。
func resolveFrameLinearIn(sorted []Row, f FrameSpec, o OrderSpec, i, keyLo, keyHi int) (lo, hi int) {
	n := len(sorted)
	if f.Type == RowsFrame {
		return resolveRowsFrame(n, f, i)
	}
	if sorted[i].KeyNull {
		return i, i
	}
	v := sorted[i].OrderKey

	// 起点：独立二分。
	switch f.Start.Kind {
	case UnboundedPreceding:
		lo = keyLo
	default:
		x := rangeThresholdDir(f.Start, v, o.Dir)
		if o.Dir == ASC {
			// 升序：第一个 key >= x，不满足（key<x）时弃左半。
			l, r := keyLo, keyHi+1
			for l < r {
				m := l + (r-l)/2
				if sorted[m].OrderKey >= x {
					r = m
				} else {
					l = m + 1
				}
			}
			lo = l
		} else {
			// 降序：第一个 key <= x，不满足（key>x）时弃左半。
			l, r := keyLo, keyHi+1
			for l < r {
				m := l + (r-l)/2
				if sorted[m].OrderKey <= x {
					r = m
				} else {
					l = m + 1
				}
			}
			lo = l
		}
	}
	// 终点：独立二分，找最后一个满足 endMatch 的位置。
	switch f.End.Kind {
	case UnboundedFollowing:
		hi = keyHi
	case UnboundedPreceding:
		hi = -1
	default:
		x := rangeThresholdDir(f.End, v, o.Dir)
		if o.Dir == ASC {
			// 升序：最后一个 key <= x，满足时弃左半（向右压）。
			l, r := keyLo-1, keyHi
			for l < r {
				m := r - (r-l)/2
				if sorted[m].OrderKey <= x {
					l = m
				} else {
					r = m - 1
				}
			}
			hi = l
		} else {
			// 降序：最后一个 key >= x。
			l, r := keyLo-1, keyHi
			for l < r {
				m := r - (r-l)/2
				if sorted[m].OrderKey >= x {
					l = m
				} else {
					r = m - 1
				}
			}
			hi = l
		}
	}
	// 空帧统一哨兵 (-1,-1)，状态层只认这一种表示。
	if lo > hi || lo > keyHi || hi < keyLo {
		return -1, -1
	}
	return lo, hi
}

// rangeThreshold 把 RANGE 边界换算为阈值（升序约定）：
// Preceding 为 v-offset，Following 为 v+offset。
func rangeThreshold(b FrameBound, v float64) float64 {
	switch b.Kind {
	case CurrentRow:
		return v
	case Preceding:
		return v - b.Offset
	case Following:
		return v + b.Offset
	}
	return v
}

// rangeThresholdDir 方向感知的阈值换算。
// 降序下"向前 PRECEDING"对应更大的值，故偏移符号取反。
func rangeThresholdDir(b FrameBound, v float64, dir Direction) float64 {
	if dir == ASC {
		return rangeThreshold(b, v)
	}
	switch b.Kind {
	case Preceding:
		return v + b.Offset
	case Following:
		return v - b.Offset
	}
	return v
}

// startMatch 帧起点谓词：ASC 第一个 key>=x；DESC 第一个 key<=x。
func startMatch(o OrderSpec, key, x float64) bool {
	if o.Dir == ASC {
		return key >= x
	}
	return key <= x
}

// endMatch 帧终点谓词：ASC 最后一个 key<=x；DESC 最后一个 key>=x。
func endMatch(o OrderSpec, key, x float64) bool {
	if o.Dir == ASC {
		return key <= x
	}
	return key >= x
}

func resolveRangeFrame(sorted []Row, f FrameSpec, o OrderSpec, i int) (lo, hi int) {
	keyLo, keyHi := keyRegion(sorted, o)
	return resolveRangeFrameIn(sorted, f, o, i, keyLo, keyHi)
}

func resolveRangeFrameIn(sorted []Row, f FrameSpec, o OrderSpec, i, keyLo, keyHi int) (lo, hi int) {
	n := len(sorted)
	ki := keyIndex{sorted: sorted, dir: o.Dir, lo: keyLo, hi: keyHi}

	// 当前行排序键为 NULL：标准语义下帧只含当前行。
	if sorted[i].KeyNull {
		return i, i
	}
	v := sorted[i].OrderKey

	// 起点。
	switch f.Start.Kind {
	case UnboundedPreceding:
		lo = 0
	case CurrentRow:
		lo = ki.lowerStart(v)
	case Preceding:
		if o.Dir == ASC {
			lo = ki.lowerStart(v - f.Start.Offset)
		} else {
			lo = ki.lowerStart(v + f.Start.Offset)
		}
	case Following:
		if o.Dir == ASC {
			lo = ki.lowerStart(v + f.Start.Offset)
		} else {
			lo = ki.lowerStart(v - f.Start.Offset)
		}
	case UnboundedFollowing:
		lo = n
	}

	// 终点。
	switch f.End.Kind {
	case UnboundedFollowing:
		hi = n - 1
	case CurrentRow:
		hi = ki.upperEnd(v)
	case Following:
		if o.Dir == ASC {
			hi = ki.upperEnd(v + f.End.Offset)
		} else {
			hi = ki.upperEnd(v - f.End.Offset)
		}
	case Preceding:
		if o.Dir == ASC {
			hi = ki.upperEnd(v - f.End.Offset)
		} else {
			hi = ki.upperEnd(v + f.End.Offset)
		}
	case UnboundedPreceding:
		hi = -1
	}
	// RANGE 帧只覆盖非空键位置：NULL 段（NullsFirst 的头部 / NullsLast 的尾部）
	// 必须从结果区间中剔除，再与 [lo, hi] 求交。
	if lo <= hi {
		lo = max(lo, ki.lo)
		hi = min(hi, ki.hi)
	}
	if lo > hi || lo >= n || hi < 0 {
		return -1, -1
	}
	return lo, hi
}
