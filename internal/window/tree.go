package window

import "sort"

// CountTree 是建在压缩值域上的计数线段树。
// 每个叶子代表一个不同的非空值并记录它在当前帧里出现的次数；
// 内部节点是子树计数之和。SUM/MIN/MAX/MEDIAN/AVG 都从这一棵树导出，
// 每次 Add/Remove 为 O(log V)，V 为分区内不同值的数量。
//
// 这样“减不掉”的 MIN/MAX 不需要维护成对堆，中位数也不需要两个堆，
// 统一在 O(log n) 内回答：极值取最左/最右非空叶子，
// 中位数是计数意义下的第 k 小（偶数个时取中间两个值的算术平均）。
type CountTree struct {
	values []float64 // 有序去重值，下标 0..V-1
	cnt    []int32   // 完全二叉树，叶子位于 V..2V-1
	size   int
}

// NewCountTree 用分区内全部非空值建树（先排序去重）。
func NewCountTree(vals []float64) *CountTree {
	u := uniqueSorted(vals)
	v := len(u)
	// 叶子层取 2 的幂：多余叶子保持计数 0，不影响极值/分位数查询
	size := 1
	for size < v {
		size <<= 1
	}
	t := &CountTree{
		values: u,
		cnt:    make([]int32, 2*size),
		size:   size,
	}
	return t
}

func uniqueSorted(vals []float64) []float64 {
	if len(vals) == 0 {
		return nil
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	out := cp[:1]
	for i := 1; i < len(cp); i++ {
		if cp[i] != out[len(out)-1] {
			out = append(out, cp[i])
		}
	}
	return out
}

// Leaves 返回叶子层容量（2 的幂）。
func (t *CountTree) Leaves() int { return t.size }

func (t *CountTree) leafIndex(v float64) int {
	return sort.SearchFloat64s(t.values, v)
}

// Add 把一个值的出现次数 +1。
func (t *CountTree) Add(v float64) { t.add(v, 1) }

// Remove 把一个值的出现次数 -1。
func (t *CountTree) Remove(v float64) { t.add(v, -1) }

func (t *CountTree) add(v float64, delta int32) {
	if t.size == 0 {
		return
	}
	idx := t.size + t.leafIndex(v)
	t.cnt[idx] += delta
	for idx >>= 1; idx >= 1; idx >>= 1 {
		t.cnt[idx] = t.cnt[idx<<1] + t.cnt[idx<<1|1]
		if idx == 1 {
			break
		}
	}
}

// Total 返回帧内非空值总数。
func (t *CountTree) Total() int {
	if t.size == 0 {
		return 0
	}
	return int(t.cnt[1])
}

// Min 返回最小值，空帧返回 nil。
func (t *CountTree) Min() *float64 {
	if t.size == 0 || t.cnt[1] == 0 {
		return nil
	}
	idx := 1
	for idx < t.size {
		if t.cnt[idx<<1] > 0 {
			idx <<= 1
		} else {
			idx = idx<<1 | 1
		}
	}
	v := t.values[idx-t.size]
	return &v
}

// Max 返回最大值，空帧返回 nil。
func (t *CountTree) Max() *float64 {
	if t.size == 0 || t.cnt[1] == 0 {
		return nil
	}
	idx := 1
	for idx < t.size {
		if t.cnt[idx<<1|1] > 0 {
			idx = idx<<1 | 1
		} else {
			idx <<= 1
		}
	}
	v := t.values[idx-t.size]
	return &v
}

// Median 返回中位数：奇数个取第 (n+1)/2 小；
// 偶数个取第 n/2 小与第 n/2+1 小的平均（PERCENTILE_CONT 语义）。
func (t *CountTree) Median() *float64 {
	total := t.Total()
	if total == 0 {
		return nil
	}
	if total&1 == 1 {
		v := t.kth((total + 1) / 2)
		return &v
	}
	a := t.kth(total / 2)
	b := t.kth(total/2 + 1)
	m := (a + b) / 2
	return &m
}

// kth 返回计数意义下第 k 小的值，k 从 1 开始。
func (t *CountTree) kth(k int) float64 {
	idx := 1
	for idx < t.size {
		left := t.cnt[idx<<1]
		if k <= int(left) {
			idx <<= 1
		} else {
			k -= int(left)
			idx = idx<<1 | 1
		}
	}
	return t.values[idx-t.size]
}
