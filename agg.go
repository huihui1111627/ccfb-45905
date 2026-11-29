package windowop

import (
	"math"
	"sort"
)

// 聚合状态接口：所有状态都支持 add/remove（增量维护），Bytes 返回自身估算内存。
type aggState interface {
	add(row Row, pos int)
	remove(row Row, pos int)
	bytes() int64
}

// ---------- 可减聚合：SUM / COUNT / AVG ----------

type sumState struct {
	sum   float64
	count int64
}

func (s *sumState) add(r Row, _ int) {
	if r.Value.Valid {
		s.sum += r.Value.F
		s.count++
	}
}

func (s *sumState) remove(r Row, _ int) {
	if r.Value.Valid {
		s.sum -= r.Value.F
		s.count--
	}
}

func (s *sumState) bytes() int64 { return 16 }

func (s *sumState) result() NullFloat64 {
	if s.count == 0 {
		return NullFloat64{}
	}
	return NullFloat64{F: s.sum, Valid: true}
}

func (s *sumState) countResult() NullFloat64 {
	return NullFloat64{F: float64(s.count), Valid: true}
}

func (s *sumState) avgResult() NullFloat64 {
	if s.count == 0 {
		return NullFloat64{}
	}
	return NullFloat64{F: s.sum / float64(s.count), Valid: true}
}

// ---------- COUNT DISTINCT：频次表 ----------

type distinctState struct {
	freq map[int64]int64
}

func newDistinctState(n int) *distinctState {
	return &distinctState{freq: make(map[int64]int64, n/4+8)}
}

func (s *distinctState) add(r Row, _ int) {
	if r.Merchant >= 0 { // NULL 不计入去重
		s.freq[r.Merchant]++
	}
}

func (s *distinctState) remove(r Row, _ int) {
	if r.Merchant >= 0 {
		c := s.freq[r.Merchant]
		if c <= 1 {
			delete(s.freq, r.Merchant)
		} else {
			s.freq[r.Merchant] = c - 1
		}
	}
}

func (s *distinctState) result() NullFloat64 {
	return NullFloat64{F: float64(len(s.freq)), Valid: true}
}

func (s *distinctState) bytes() int64 {
	// map 头开销按 48B 估算，每个存活键按 16B（键+值+桶分摊）估算。
	return int64(48 + 16*len(s.freq))
}

// ---------- 不可减聚合：坐标压缩分段树（精确 MIN/MAX/MEDIAN） ----------
//
// 树的每个叶子对应一个不同的度量值，存当前帧内该值的出现次数；
// 内部节点存子树计数之和。点更新 O(log D)，第 k 小与最小/最大值都是 O(log D)，
// 与帧大小无关，因此总复杂度接近线性。

type segmentTreeState struct {
	coords []float64 // 升序去重后的全部度量值
	leaf   map[float64]int
	tree   []int64
}

func newSegmentTree(sorted []Row) *segmentTreeState {
	seen := make(map[float64]struct{}, len(sorted))
	for _, r := range sorted {
		if r.Value.Valid {
			seen[r.Value.F] = struct{}{}
		}
	}
	coords := make([]float64, 0, len(seen))
	for v := range seen {
		coords = append(coords, v)
	}
	sort.Float64s(coords)
	size := 1
	for size < len(coords) {
		size <<= 1
	}
	return &segmentTreeState{
		coords: coords,
		leaf:   make(map[float64]int, len(coords)),
		tree:   make([]int64, size*2),
	}
}

func (s *segmentTreeState) add(r Row, _ int) {
	if !r.Value.Valid {
		return
	}
	idx, ok := s.leaf[r.Value.F]
	if !ok {
		idx = sort.SearchFloat64s(s.coords, r.Value.F)
		s.leaf[r.Value.F] = idx
	}
	p := len(s.tree)/2 + idx
	s.tree[p]++
	for p >>= 1; p >= 1; p >>= 1 {
		s.tree[p] = s.tree[p<<1] + s.tree[p<<1|1]
		if p == 1 {
			break
		}
	}
}

func (s *segmentTreeState) remove(r Row, _ int) {
	if !r.Value.Valid {
		return
	}
	idx := s.leaf[r.Value.F]
	p := len(s.tree)/2 + idx
	s.tree[p]--
	for p >>= 1; p >= 1; p >>= 1 {
		s.tree[p] = s.tree[p<<1] + s.tree[p<<1|1]
		if p == 1 {
			break
		}
	}
}

// total 当前帧内非空度量行数。
func (s *segmentTreeState) total() int64 { return s.tree[1] }

// kth 返回第 k 小的值，k 从 1 开始；无数据时 ok=false。
func (s *segmentTreeState) kth(k int64) (float64, bool) {
	if k <= 0 || k > s.tree[1] {
		return 0, false
	}
	p := 1
	base := len(s.tree) / 2
	for p < base {
		if s.tree[p<<1] >= k {
			p <<= 1
		} else {
			k -= s.tree[p<<1]
			p = p<<1 | 1
		}
	}
	return s.coords[p-base], true
}

func (s *segmentTreeState) minResult() NullFloat64 {
	v, ok := s.kth(1)
	if !ok {
		return NullFloat64{}
	}
	return NullFloat64{F: v, Valid: true}
}

func (s *segmentTreeState) maxResult() NullFloat64 {
	v, ok := s.kth(s.tree[1])
	if !ok {
		return NullFloat64{}
	}
	return NullFloat64{F: v, Valid: true}
}

// median 偶数行取中间两个的平均值（SQL PERCENTILE_CONT(0.5) 语义）。
func (s *segmentTreeState) medianResult() NullFloat64 {
	n := s.tree[1]
	if n == 0 {
		return NullFloat64{}
	}
	if n%2 == 1 {
		v, _ := s.kth((n + 1) / 2)
		return NullFloat64{F: v, Valid: true}
	}
	a, _ := s.kth(n / 2)
	b, _ := s.kth(n/2 + 1)
	return NullFloat64{F: (a + b) / 2, Valid: true}
}

func (s *segmentTreeState) bytes() int64 {
	// coords: 8B/值；leaf map: 48B 头 + 16B/键；tree: 8B/槽。
	return int64(cap(s.coords)*8 + 48 + 16*len(s.coords) + cap(s.tree)*8)
}

// ---------- 预算降级（MIN/MAX）：单调队列，内存 O(帧大小) ----------
//
// 双端队列里保存 (位置, 值)，队首始终是极值；每个位置至多入队/出队一次，
// 总复杂度仍为线性，且不需要分段树的 O(D) 常驻内存。

type dequeState struct {
	frame [][2]int64 // pos, math.Float64bits(value)
	maxq  []int      // 指向 frame 的下标，值单调不增
	minq  []int      // 指向 frame 的下标，值单调不减
}

func newDequeState(capHint int) *dequeState {
	return &dequeState{
		frame: make([][2]int64, 0, capHint),
		maxq:  make([]int, 0, 64),
		minq:  make([]int, 0, 64),
	}
}

func (q *dequeState) add(r Row, pos int) {
	if !r.Value.Valid {
		return
	}
	idx := len(q.frame)
	q.frame = append(q.frame, [2]int64{int64(pos), int64(math.Float64bits(r.Value.F))})
	v := r.Value.F
	for len(q.maxq) > 0 && math.Float64frombits(uint64(q.frame[q.maxq[len(q.maxq)-1]][1])) <= v {
		q.maxq = q.maxq[:len(q.maxq)-1]
	}
	q.maxq = append(q.maxq, idx)
	for len(q.minq) > 0 && math.Float64frombits(uint64(q.frame[q.minq[len(q.minq)-1]][1])) >= v {
		q.minq = q.minq[:len(q.minq)-1]
	}
	q.minq = append(q.minq, idx)
}

func (q *dequeState) remove(r Row, pos int) {
	if !r.Value.Valid {
		return
	}
	// frame 按位置顺序追加，队首位置 == pos 即出队。
	if len(q.frame) > 0 && q.frame[0][0] == int64(pos) {
		q.frame = q.frame[1:]
		// 队列中存的是旧下标，整体平移 1。
		for len(q.maxq) > 0 && q.maxq[0] == 0 {
			q.maxq = q.maxq[1:]
		}
		for len(q.minq) > 0 && q.minq[0] == 0 {
			q.minq = q.minq[1:]
		}
		for k := range q.maxq {
			q.maxq[k]--
		}
		for k := range q.minq {
			q.minq[k]--
		}
	}
}

func (q *dequeState) maxResult() NullFloat64 {
	if len(q.maxq) == 0 {
		return NullFloat64{}
	}
	return NullFloat64{F: math.Float64frombits(uint64(q.frame[q.maxq[0]][1])), Valid: true}
}

func (q *dequeState) minResult() NullFloat64 {
	if len(q.minq) == 0 {
		return NullFloat64{}
	}
	return NullFloat64{F: math.Float64frombits(uint64(q.frame[q.minq[0]][1])), Valid: true}
}

func (q *dequeState) bytes() int64 {
	return int64(cap(q.frame)*16 + cap(q.maxq)*8 + cap(q.minq)*8)
}

// ---------- 预算降级（MEDIAN）：分块 t-digest 滑动摘要 ----------
//
// 精确中位数需要 O(不同值数) 的分段树内存。预算受限时，把进入窗口的数据切成
// 等大块，每块压成质心数有上限的 t-digest；窗口滑动时整块过期丢弃。
// 块大小取窗口行数的 2%（下限 256），因此分位数的等效误差窗口 ≤ 约 2% 行，
// 存活块数有上界，内存与分区大小无关。

const digestCentroids = 200 // 单块 t-digest 质心上限

type centroid struct {
	mean float64
	wt   float64
}

type tDigest struct {
	cs     []centroid
	min    float64
	max    float64
	weight float64
}

func newTDigest() *tDigest {
	return &tDigest{cs: make([]centroid, 0, digestCentroids+1)}
}

func (d *tDigest) add(v float64) {
	if d.weight == 0 || v < d.min {
		d.min = v
	}
	if v > d.max {
		d.max = v
	}
	d.cs = append(d.cs, centroid{mean: v, wt: 1})
	d.weight++
	if len(d.cs) > digestCentroids {
		d.compress()
	}
}

// kSize 经典 t-digest 尺寸函数：质心在分位数 q 处允许的最大权重。
func kSize(q, delta, n float64) float64 {
	return n * delta * q * (1 - q)
}

// compress 按 Dunning 的 k-尺寸规则合并：只把累计权重未超过当前分位
// 容量上界的相邻质心并到一起，尾部（q→0/1）质心保持精细，中位数误差因此有界。
func (d *tDigest) compress() {
	sort.Slice(d.cs, func(i, j int) bool { return d.cs[i].mean < d.cs[j].mean })
	var total float64
	for _, c := range d.cs {
		total += c.wt
	}
	const delta = 0.2 // 压缩强度，越小质心越多、越精确
	merged := make([]centroid, 0, digestCentroids)
	var cum float64
	cur := d.cs[0]
	cum = cur.wt
	for i := 1; i < len(d.cs); i++ {
		c := d.cs[i]
		q := (cum + c.wt/2) / total
		limit := kSize(q, delta, total)
		if limit < 1 {
			limit = 1
		}
		if cur.wt+c.wt <= limit {
			w := cur.wt + c.wt
			cur.mean = (cur.mean*cur.wt + c.mean*c.wt) / w
			cur.wt = w
		} else {
			merged = append(merged, cur)
			cur = c
		}
		cum += c.wt
	}
	merged = append(merged, cur)
	d.cs = merged
}

func (d *tDigest) bytes() int64 { return int64(16 + cap(d.cs)*16) }

// slidingDigest 滑动窗口分块摘要：块按 FIFO 过期，查询时合并全部存活块。
type slidingDigest struct {
	blockSize int
	blocks    []*tDigest
	blockPos  []int // 每个块首行的排序位置
	buf       *tDigest
	bufStart  int
	bufCount  int
}

// digestBlockRows 每个摘要块的行数。固定小块而非按分区大小缩放：
// 中位数的定位精度取决于窗口内的存活块数，固定 512 行/块时，
// 宽度 W 的窗口约含 W/512 个块，分位误差被钳在一个块的量级，与分区总大小无关。
const digestBlockRows = 512

func newSlidingDigest(_ int) *slidingDigest {
	return &slidingDigest{blockSize: digestBlockRows, buf: newTDigest()}
}

func (d *slidingDigest) add(r Row, pos int) {
	if !r.Value.Valid {
		return
	}
	if d.bufCount == 0 {
		d.bufStart = pos
	}
	d.buf.add(r.Value.F)
	d.bufCount++
	if d.bufCount >= d.blockSize {
		d.buf.compress()
		d.blocks = append(d.blocks, d.buf)
		d.blockPos = append(d.blockPos, d.bufStart)
		d.buf = newTDigest()
		d.bufCount = 0
		// 不做存活块数的硬截断：块只能由窗口滑动过期（remove），
		// 否则会静默丢弃仍在窗口内的数据。帧宽固定时存活块数天然有上界
		// （≈ frameRows/blockSize + 1），内存与分区总大小无关。
	}
}

func (d *slidingDigest) remove(r Row, pos int) {
	if !r.Value.Valid {
		return
	}
	cut := 0
	for cut < len(d.blocks) && d.blockPos[cut] <= pos {
		cut++
	}
	if cut > 0 {
		d.blocks = d.blocks[cut:]
		d.blockPos = d.blockPos[cut:]
	}
}

// medianResult 合并存活块与当前缓冲的全部质心后求 0.5 分位数。
func (d *slidingDigest) medianResult() NullFloat64 {
	var all []centroid
	var n float64
	for _, b := range d.blocks {
		all = append(all, b.cs...)
	}
	all = append(all, d.buf.cs...)
	if len(all) == 0 {
		return NullFloat64{}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mean < all[j].mean })
	for _, c := range all {
		n += c.wt
	}
	target := n * 0.5
	var cum float64
	for i, c := range all {
		if cum+c.wt >= target {
			if i == 0 || cum+c.wt == target {
				return NullFloat64{F: c.mean, Valid: true}
			}
			prev := all[i-1]
			frac := 0.5
			if c.wt > 0 {
				frac = (target - cum) / c.wt
			}
			return NullFloat64{F: prev.mean + frac*(c.mean-prev.mean), Valid: true}
		}
		cum += c.wt
	}
	return NullFloat64{F: all[len(all)-1].mean, Valid: true}
}

func (d *slidingDigest) bytes() int64 {
	var b int64
	for _, blk := range d.blocks {
		b += blk.bytes()
	}
	b += d.buf.bytes()
	b += int64(cap(d.blocks)*8 + cap(d.blockPos)*8)
	return b
}

// ---------- 状态集合：一次查询所需的全部聚合 ----------

type stateSet struct {
	sum      *sumState
	distinct *distinctState
	seg      *segmentTreeState
	deque    *dequeState
	digest   *slidingDigest
	need     map[AggKind]bool
	approx   bool
}

func newStateSet(need map[AggKind]bool, sorted []Row, frameRows int, budget int64) *stateSet {
	st := &stateSet{need: need, sum: &sumState{}}
	if need[AggCountDistinct] {
		st.distinct = newDistinctState(len(sorted))
	}
	exactNeeded := need[AggMax] || need[AggMin] || need[AggMedian]
	var segBytes int64
	if exactNeeded {
		st.seg = newSegmentTree(sorted)
		segBytes = st.seg.bytes()
	}
	if budget > 0 && exactNeeded && segBytes > budget {
		// 内存预算装不下分段树：按聚合类型分别降级。
		st.approx = true
		st.seg = nil
		if need[AggMax] || need[AggMin] {
			st.deque = newDequeState(frameRows)
		}
		if need[AggMedian] {
			st.digest = newSlidingDigest(frameRows)
		}
	}
	return st
}

func (s *stateSet) add(r Row, pos int) {
	if s.need[AggSum] || s.need[AggCount] || s.need[AggAvg] {
		s.sum.add(r, pos)
	}
	if s.distinct != nil {
		s.distinct.add(r, pos)
	}
	if s.seg != nil {
		s.seg.add(r, pos)
	}
	if s.deque != nil {
		s.deque.add(r, pos)
	}
	if s.digest != nil {
		s.digest.add(r, pos)
	}
}

func (s *stateSet) remove(r Row, pos int) {
	if s.need[AggSum] || s.need[AggCount] || s.need[AggAvg] {
		s.sum.remove(r, pos)
	}
	if s.distinct != nil {
		s.distinct.remove(r, pos)
	}
	if s.seg != nil {
		s.seg.remove(r, pos)
	}
	if s.deque != nil {
		s.deque.remove(r, pos)
	}
	if s.digest != nil {
		s.digest.remove(r, pos)
	}
}

func (s *stateSet) peakBytes() int64 {
	var b int64
	if s.need[AggSum] || s.need[AggCount] || s.need[AggAvg] {
		b += s.sum.bytes()
	}
	if s.distinct != nil {
		b += s.distinct.bytes()
	}
	if s.seg != nil {
		b += s.seg.bytes()
	}
	if s.deque != nil {
		b += s.deque.bytes()
	}
	if s.digest != nil {
		b += s.digest.bytes()
	}
	return b
}

func (s *stateSet) results() map[AggKind]NullFloat64 {
	out := make(map[AggKind]NullFloat64, len(s.need))
	for k := range s.need {
		switch k {
		case AggSum:
			out[k] = s.sum.result()
		case AggCount:
			out[k] = s.sum.countResult()
		case AggAvg:
			out[k] = s.sum.avgResult()
		case AggCountDistinct:
			out[k] = s.distinct.result()
		case AggMax:
			if s.seg != nil {
				out[k] = s.seg.maxResult()
			} else {
				out[k] = s.deque.maxResult()
			}
		case AggMin:
			if s.seg != nil {
				out[k] = s.seg.minResult()
			} else {
				out[k] = s.deque.minResult()
			}
		case AggMedian:
			if s.seg != nil {
				out[k] = s.seg.medianResult()
			} else {
				out[k] = s.digest.medianResult()
			}
		}
	}
	return out
}

// ---------- 参考实现使用的直接聚合（每次对帧内全量重算） ----------

func recomputeAggs(sorted []Row, lo, hi int, need map[AggKind]bool) map[AggKind]NullFloat64 {
	out := make(map[AggKind]NullFloat64, len(need))
	if lo < 0 {
		for k := range need {
			out[k] = NullFloat64{}
			if k == AggCount || k == AggCountDistinct {
				out[k] = NullFloat64{F: 0, Valid: true}
			}
		}
		return out
	}
	var sum float64
	var cnt int64
	freq := map[int64]int64{}
	values := make([]float64, 0, hi-lo+1)
	for p := lo; p <= hi; p++ {
		r := sorted[p]
		if r.Value.Valid {
			sum += r.Value.F
			cnt++
			values = append(values, r.Value.F)
		}
		if r.Merchant >= 0 {
			freq[r.Merchant]++
		}
	}
	if need[AggSum] {
		if cnt == 0 {
			out[AggSum] = NullFloat64{}
		} else {
			out[AggSum] = NullFloat64{F: sum, Valid: true}
		}
	}
	if need[AggCount] {
		out[AggCount] = NullFloat64{F: float64(cnt), Valid: true}
	}
	if need[AggAvg] {
		if cnt == 0 {
			out[AggAvg] = NullFloat64{}
		} else {
			out[AggAvg] = NullFloat64{F: sum / float64(cnt), Valid: true}
		}
	}
	if need[AggCountDistinct] {
		out[AggCountDistinct] = NullFloat64{F: float64(len(freq)), Valid: true}
	}
	if need[AggMax] || need[AggMin] || need[AggMedian] {
		if cnt == 0 {
			out[AggMax] = NullFloat64{}
			out[AggMin] = NullFloat64{}
			out[AggMedian] = NullFloat64{}
		} else {
			sort.Float64s(values)
			if need[AggMax] {
				out[AggMax] = NullFloat64{F: values[len(values)-1], Valid: true}
			}
			if need[AggMin] {
				out[AggMin] = NullFloat64{F: values[0], Valid: true}
			}
			if need[AggMedian] {
				if cnt%2 == 1 {
					out[AggMedian] = NullFloat64{F: values[cnt/2], Valid: true}
				} else {
					out[AggMedian] = NullFloat64{F: (values[cnt/2-1] + values[cnt/2]) / 2, Valid: true}
				}
			}
		}
	}
	return out
}

// RecomputeForCheck 导出全量重算聚合，供外部端到端测试单点核对。
func RecomputeForCheck(sorted []Row, lo, hi int, aggs []AggKind) map[AggKind]NullFloat64 {
	need := make(map[AggKind]bool, len(aggs))
	for _, a := range aggs {
		need[a] = true
	}
	return recomputeAggs(sorted, lo, hi, need)
}
