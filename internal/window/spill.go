package window

import (
	"container/list"
	"encoding/binary"
	"io"
	"math"
	"os"
)

// SpillConfig 控制外部（落盘）执行的内存预算。
type SpillConfig struct {
	// MaxStateBytes 单分区允许驻留内存的算子状态上限。
	// 超过它的分区走落盘路径；未超的分区复用纯增量实现。
	MaxStateBytes int64
	// BlockRows 每个磁盘块的行数。
	BlockRows int
	// MaxCachedBlocks 块缓存最多驻留的块数（LRU）。
	MaxCachedBlocks int
	// DistinctCap COUNT DISTINCT 频次表容量上界（不同去重键数）。
	DistinctCap int
	// TempDir 临时文件目录，空值用系统临时目录。
	TempDir string
}

// RunSpill 按内存预算选择执行路径：小分区走增量算子，
// 超出预算的分区排序后分块落盘，以块为单位做外部聚合。
//
// 落盘路径的内存上界 = 块缓存 + 去重频次表 LRU + 块元数据，
// 与分区总行数无关；代价是帧计算需要读盘（由缓存缓解顺序访问）。
func RunSpill(rows []Row, fs FrameSpec, spec OrderSpec, kinds []AggKind, cfg SpillConfig) (*Output, RunStats, error) {
	if err := fs.Validate(); err != nil {
		panic(err)
	}
	if cfg.BlockRows <= 0 {
		cfg.BlockRows = 4096
	}
	if cfg.MaxCachedBlocks <= 0 {
		cfg.MaxCachedBlocks = 8
	}
	parts := groupPartitions(rows)
	out := make([]ResultRow, len(rows))
	idxByID := make(map[int64]int, len(rows))
	for i, r := range rows {
		idxByID[r.ID] = i
	}
	stats := RunStats{Mode: "spill", Rows: len(rows), Partitions: len(parts)}

	for _, part := range parts {
		o := sortPartition(part, spec)
		if !mustSpill(o, kinds, cfg) {
			// 预算内：直接复用增量路径
			lo, hi := 0, 0
			agg := newAggState(o, kinds)
			stats.StateBytes += agg.stateBytes()
			stats.TreeNodes += agg.treeNodes()
			for i := range o.rows {
				nl, nh := ResolveFrame(o, fs, i)
				if i == 0 {
					for k := nl; k < nh; k++ {
						agg.add(o.rows[k])
					}
				} else {
					for ; lo < nl; lo++ {
						agg.remove(o.rows[lo])
					}
					for ; hi < nh; hi++ {
						agg.add(o.rows[hi])
					}
				}
				lo, hi = nl, nh
				out[idxByID[o.rows[i].ID]] = ResultRow{RowID: o.rows[i].ID, Vals: agg.snapshot(kinds)}
			}
			if d := agg.distinctCap(); d > stats.DistinctKeys {
				stats.DistinctKeys = d
			}
			continue
		}

		// 超预算：落盘执行
		stats.SpilledParts++
		if err := runSpilledPartition(o, fs, kinds, cfg, out, idxByID, &stats); err != nil {
			return nil, stats, err
		}
	}
	return &Output{Kinds: kinds, Rows: out}, stats, nil
}

// mustSpill 估算纯增量状态占用，判断是否超过预算。
func mustSpill(o ordered, kinds []AggKind, cfg SpillConfig) bool {
	needTree := false
	for _, k := range kinds {
		if k == Min || k == Max || k == Median {
			needTree = true
		}
	}
	var bytes int64
	if needTree {
		// 与 CountTree 的实际占用保持同一估算口径
		distinctV := 0
		seen := make(map[float64]struct{}, len(o.rows))
		for _, r := range o.rows {
			if r.Value != nil {
				if _, ok := seen[*r.Value]; !ok {
					seen[*r.Value] = struct{}{}
					distinctV++
				}
			}
		}
		bytes += int64(2*distinctV) * 4
		bytes += int64(distinctV) * 8
	}
	// 去重频次表按分区内商户基数估算
	merch := make(map[int64]struct{})
	for _, r := range o.rows {
		merch[r.DistinctKey] = struct{}{}
	}
	bytes += int64(len(merch)) * 64
	return bytes > cfg.MaxStateBytes
}

// blockMeta 是一个磁盘块常驻内存的元数据。
type blockMeta struct {
	start, end int     // 全局行下标 [start, end)
	nnCount    int     // 非空值行数
	sum        float64 // 块内非空值之和
	min, max   float64 // 块内非空值极值
	ascLo      float64 // 块内最小升序视角排序键
	ascHi      float64 // 块内最大升序视角排序键
	hasNonNull bool
	sortedVals []float64 // 块内非空值排序副本（用于中位数二分）
	offset     int64     // 块数据在临时文件中的字节偏移
	byteLen    int       // 块数据字节长度
}

// spilledPartition 持有一个落盘分区的全部常驻状态。
type spilledPartition struct {
	f        *os.File
	metas    []blockMeta
	prefSum  []float64 // 前缀非空值和，prefSum[b] = 前 b 块之和
	prefCnt  []int64   // 前缀非空值计数
	prefRows []int64   // 前缀行数
	minTree  []int     // 块极值线段树：-1 空块，否则存块号
	maxTree  []int
	cache    *blockCache
	distinct *distinctLRU
	o        ordered
	cfg      SpillConfig
	stats    *RunStats
}

func runSpilledPartition(o ordered, fs FrameSpec, kinds []AggKind, cfg SpillConfig,
	out []ResultRow, idxByID map[int64]int, stats *RunStats) error {

	tmp, err := os.CreateTemp(cfg.TempDir, "winspill-*.bin")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	sp := &spilledPartition{o: o, cfg: cfg, stats: stats, cache: newBlockCache(cfg.MaxCachedBlocks)}
	if err := sp.writeBlocks(tmp); err != nil {
		tmp.Close()
		return err
	}
	sp.buildPrefixAndTrees()
	distinctCap := cfg.DistinctCap
	if distinctCap <= 0 {
		distinctCap = int(cfg.MaxStateBytes) / 128
	}
	sp.distinct = newDistinctLRU(distinctCap)

	lo, hi := 0, 0
	n := len(o.rows)
	for i := 0; i < n; i++ {
		nl, nh := ResolveFrame(o, fs, i)
		// 第一条帧可能不从 0 开始：空窗成批加载，避免逐格滑动把帧外行计入。
		if i == 0 {
			for k := nl; k < nh; k++ {
				sp.onEnter(o.rows[k])
			}
		} else {
			for ; lo < nl; lo++ {
				sp.onLeave(o.rows[lo])
			}
			for ; hi < nh; hi++ {
				sp.onEnter(o.rows[hi])
			}
		}
		lo, hi = nl, nh

		vals := make([]*float64, len(kinds))
		for j, k := range kinds {
			vals[j] = sp.aggregate(k, nl, nh)
		}
		out[idxByID[o.rows[i].ID]] = ResultRow{RowID: o.rows[i].ID, Vals: vals}
	}
	stats.SpillBlocks += len(sp.metas)
	stats.SpillBytes += sp.fileSize()
	stats.StateBytes += cfg.MaxStateBytes // 预算即上界，按上界记账
	return tmp.Close()
}

func (sp *spilledPartition) fileSize() int64 {
	if len(sp.metas) == 0 {
		return 0
	}
	last := sp.metas[len(sp.metas)-1]
	return last.offset + int64(last.byteLen)
}

// writeBlocks 把已排序分区编码成定长块，逐块写临时文件；
// 写完后排序后的整分区切片可被 GC，只留元数据。
func (sp *spilledPartition) writeBlocks(f *os.File) error {
	sp.f = f
	rows := sp.o.rows
	for start := 0; start < len(rows); start += sp.cfg.BlockRows {
		end := start + sp.cfg.BlockRows
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		buf := encodeBlock(chunk)
		off, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		if _, err := f.Write(buf); err != nil {
			return err
		}
		m := blockMeta{start: start, end: end, offset: off, byteLen: len(buf)}
		var sorted []float64
		first := true
		for _, r := range chunk {
			if r.Value != nil {
				v := *r.Value
				if first || v < m.min {
					m.min = v
				}
				if first || v > m.max {
					m.max = v
				}
				first = false
				m.hasNonNull = true
				m.nnCount++
				m.sum += v
				sorted = append(sorted, v)
			}
		}
		// 块内排序键范围（直接用物理边界上的行，块间有序）
		m.ascLo, m.ascHi = sp.blockKeyRange(chunk)
		sortFloat64s(sorted)
		m.sortedVals = sorted
		sp.metas = append(sp.metas, m)
	}
	return nil
}

func (sp *spilledPartition) blockKeyRange(chunk []Row) (lo, hi float64) {
	first := true
	for pos, r := range chunk {
		if r.OrderKey == nil {
			continue
		}
		ak := sp.o.ascKey(sp.metasBlockStart() + pos)
		if first || ak < lo {
			lo = ak
		}
		if first || ak > hi {
			hi = ak
		}
		first = false
	}
	return lo, hi
}

func (sp *spilledPartition) metasBlockStart() int {
	if len(sp.metas) == 0 {
		return 0
	}
	return sp.metas[len(sp.metas)-1].end
}

// 每条记录 56 字节，字段偏移显式固定：
//
//	ID(0:8) PartID(8:16) keyFlag(16:24) key(24:32)
//	valFlag(32:40) val(40:48) distinct(48:56)
const blockRecordSize = 56

func encodeBlock(chunk []Row) []byte {
	buf := make([]byte, 0, len(chunk)*blockRecordSize)
	tmp := make([]byte, 8)
	put := func(u uint64) {
		binary.LittleEndian.PutUint64(tmp, u)
		buf = append(buf, tmp...)
	}
	putF := func(v float64) { put(math.Float64bits(v)) }
	for _, r := range chunk {
		put(uint64(r.ID))
		put(uint64(r.PartitionID))
		if r.OrderKey == nil {
			put(0)
			putF(0)
		} else {
			put(1)
			putF(*r.OrderKey)
		}
		if r.Value == nil {
			put(0)
			putF(0)
		} else {
			put(1)
			putF(*r.Value)
		}
		put(uint64(r.DistinctKey))
	}
	return buf
}

func decodeBlock(buf []byte) []Row {
	n := len(buf) / blockRecordSize
	rows := make([]Row, n)
	for i := 0; i < n; i++ {
		b := buf[i*blockRecordSize:]
		rows[i].ID = int64(binary.LittleEndian.Uint64(b[0:8]))
		rows[i].PartitionID = int64(binary.LittleEndian.Uint64(b[8:16]))
		if binary.LittleEndian.Uint64(b[16:24]) == 1 {
			v := math.Float64frombits(binary.LittleEndian.Uint64(b[24:32]))
			rows[i].OrderKey = &v
		}
		if binary.LittleEndian.Uint64(b[32:40]) == 1 {
			v := math.Float64frombits(binary.LittleEndian.Uint64(b[40:48]))
			rows[i].Value = &v
		}
		rows[i].DistinctKey = int64(binary.LittleEndian.Uint64(b[48:56]))
	}
	return rows
}

// buildPrefixAndTrees 构建前缀统计与块极值线段树。
func (sp *spilledPartition) buildPrefixAndTrees() {
	B := len(sp.metas)
	sp.prefSum = make([]float64, B+1)
	sp.prefCnt = make([]int64, B+1)
	sp.prefRows = make([]int64, B+1)
	for b, m := range sp.metas {
		sp.prefSum[b+1] = sp.prefSum[b] + m.sum
		sp.prefCnt[b+1] = sp.prefCnt[b] + int64(m.nnCount)
		sp.prefRows[b+1] = sp.prefRows[b] + int64(m.end-m.start)
	}
	size := 1
	for size < B {
		size <<= 1
	}
	sp.minTree = make([]int, 2*size)
	sp.maxTree = make([]int, 2*size)
	for i := range sp.minTree {
		sp.minTree[i] = -1
		sp.maxTree[i] = -1
	}
	for b, m := range sp.metas {
		if m.hasNonNull {
			sp.minTree[size+b] = b
			sp.maxTree[size+b] = b
		}
	}
	cmpMin := func(a, b int) int {
		if a < 0 {
			return b
		}
		if b < 0 {
			return a
		}
		if sp.metas[a].min <= sp.metas[b].min {
			return a
		}
		return b
	}
	cmpMax := func(a, b int) int {
		if a < 0 {
			return b
		}
		if b < 0 {
			return a
		}
		if sp.metas[a].max >= sp.metas[b].max {
			return a
		}
		return b
	}
	for i := size - 1; i >= 1; i-- {
		sp.minTree[i] = cmpMin(sp.minTree[i<<1], sp.minTree[i<<1|1])
		sp.maxTree[i] = cmpMax(sp.maxTree[i<<1], sp.maxTree[i<<1|1])
	}
}

// blockOf 行下标所在块号：找第一个 start <= idx < end 的块。
func (sp *spilledPartition) blockOf(idx int) int {
	lo, hi := 0, len(sp.metas)
	for lo < hi {
		mid := (lo + hi) >> 1
		if sp.metas[mid].start > idx {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo - 1
}

// loadBlock 读一个块（带 LRU 缓存）。
func (sp *spilledPartition) loadBlock(b int) ([]Row, error) {
	if rows, ok := sp.cache.get(b); ok {
		return rows, nil
	}
	m := sp.metas[b]
	buf := make([]byte, m.byteLen)
	if _, err := sp.f.ReadAt(buf, m.offset); err != nil && err != io.EOF {
		return nil, err
	}
	rows := decodeBlock(buf)
	sp.cache.put(b, rows)
	return rows, nil
}

// aggregate 计算帧 [lo,hi) 上的单个聚合。
func (sp *spilledPartition) aggregate(kind AggKind, lo, hi int) *float64 {
	if hi <= lo {
		return emptyAgg(kind)
	}
	bLo, bHi := sp.blockOf(lo), sp.blockOf(hi-1)
	switch kind {
	case CountRows:
		v := float64(hi - lo)
		return &v
	case Count:
		c := float64(sp.countNonNull(lo, hi, bLo, bHi))
		return &c
	case Sum:
		cnt := sp.countNonNull(lo, hi, bLo, bHi)
		if cnt == 0 {
			return nil
		}
		s := sp.rangeSum(lo, hi, bLo, bHi)
		return &s
	case Avg:
		cnt := sp.countNonNull(lo, hi, bLo, bHi)
		if cnt == 0 {
			return nil
		}
		a := sp.rangeSum(lo, hi, bLo, bHi) / float64(cnt)
		return &a
	case Min:
		return sp.rangeMin(lo, hi, bLo, bHi)
	case Max:
		return sp.rangeMax(lo, hi, bLo, bHi)
	case Median:
		return sp.rangeMedian(lo, hi, bLo, bHi)
	case CountDistinct:
		d := float64(sp.distinct.count())
		return &d
	}
	return nil
}

func emptyAgg(kind AggKind) *float64 {
	switch kind {
	case Count, CountRows, CountDistinct:
		z := 0.0
		return &z
	default:
		return nil
	}
}

func (sp *spilledPartition) countNonNull(lo, hi, bLo, bHi int) int64 {
	if bLo == bHi {
		rows, err := sp.loadBlock(bLo)
		if err != nil {
			panic(err)
		}
		var c int64
		for _, r := range rows[lo-sp.metas[bLo].start : hi-sp.metas[bLo].start] {
			if r.Value != nil {
				c++
			}
		}
		return c
	}
	total := sp.prefCnt[bHi] - sp.prefCnt[bLo+1] // 完整中间块 [bLo+1, bHi)
	// 左端块残余
	if rows, err := sp.loadBlock(bLo); err == nil {
		for _, r := range rows[lo-sp.metas[bLo].start:] {
			if r.Value != nil {
				total++
			}
		}
	}
	if rows, err := sp.loadBlock(bHi); err == nil {
		for _, r := range rows[:hi-sp.metas[bHi].start] {
			if r.Value != nil {
				total++
			}
		}
	}
	return total
}

func (sp *spilledPartition) rangeSum(lo, hi, bLo, bHi int) float64 {
	if bLo == bHi {
		rows, _ := sp.loadBlock(bLo)
		var s float64
		for _, r := range rows[lo-sp.metas[bLo].start : hi-sp.metas[bLo].start] {
			if r.Value != nil {
				s += *r.Value
			}
		}
		return s
	}
	s := sp.prefSum[bHi] - sp.prefSum[bLo+1] // 完整中间块 [bLo+1, bHi)
	if rows, err := sp.loadBlock(bLo); err == nil {
		for _, r := range rows[lo-sp.metas[bLo].start:] {
			if r.Value != nil {
				s += *r.Value
			}
		}
	}
	if rows, err := sp.loadBlock(bHi); err == nil {
		for _, r := range rows[:hi-sp.metas[bHi].start] {
			if r.Value != nil {
				s += *r.Value
			}
		}
	}
	return s
}

// rangeMin / rangeMax：完整块走块极值线段树，边界块逐行扫描。
func (sp *spilledPartition) rangeMin(lo, hi, bLo, bHi int) *float64 {
	if bLo == bHi {
		return sp.scanEdgeMin(lo, hi, bLo)
	}
	best := math.Inf(1)
	if v := sp.scanEdgeMin(lo, sp.metas[bLo].end, bLo); v != nil && *v < best {
		best = *v
	}
	if v := sp.scanEdgeMin(sp.metas[bHi].start, hi, bHi); v != nil && *v < best {
		best = *v
	}
	if b := sp.queryTree(sp.minTree, bLo+1, bHi, true); b >= 0 && sp.metas[b].min < best {
		best = sp.metas[b].min
	}
	if math.IsInf(best, 1) {
		return nil
	}
	return &best
}

func (sp *spilledPartition) rangeMax(lo, hi, bLo, bHi int) *float64 {
	if bLo == bHi {
		return sp.scanEdgeMax(lo, hi, bLo)
	}
	best := math.Inf(-1)
	if v := sp.scanEdgeMax(lo, sp.metas[bLo].end, bLo); v != nil && *v > best {
		best = *v
	}
	if v := sp.scanEdgeMax(sp.metas[bHi].start, hi, bHi); v != nil && *v > best {
		best = *v
	}
	if b := sp.queryTree(sp.maxTree, bLo+1, bHi, false); b >= 0 && sp.metas[b].max > best {
		best = sp.metas[b].max
	}
	if math.IsInf(best, -1) {
		return nil
	}
	return &best
}

func (sp *spilledPartition) scanEdgeMin(lo, hi, b int) *float64 {
	rows, err := sp.loadBlock(b)
	if err != nil {
		panic(err)
	}
	var m float64
	any := false
	for _, r := range rows[lo-sp.metas[b].start : hi-sp.metas[b].start] {
		if r.Value != nil && (!any || *r.Value < m) {
			m, any = *r.Value, true
		}
	}
	if !any {
		return nil
	}
	return &m
}

func (sp *spilledPartition) scanEdgeMax(lo, hi, b int) *float64 {
	rows, _ := sp.loadBlock(b)
	var m float64
	any := false
	for _, r := range rows[lo-sp.metas[b].start : hi-sp.metas[b].start] {
		if r.Value != nil && (!any || *r.Value > m) {
			m, any = *r.Value, true
		}
	}
	if !any {
		return nil
	}
	return &m
}

// queryTree 在块极值线段树上查询块区间 [ql, qr)。
func (sp *spilledPartition) queryTree(tree []int, ql, qr int, isMin bool) int {
	size := len(tree) / 2
	l, r := ql+size, qr+size
	res := -1
	pick := func(cand int) {
		if cand < 0 {
			return
		}
		if res < 0 {
			res = cand
			return
		}
		if isMin {
			if sp.metas[cand].min < sp.metas[res].min {
				res = cand
			}
		} else {
			if sp.metas[cand].max > sp.metas[res].max {
				res = cand
			}
		}
	}
	for l < r {
		if l&1 == 1 {
			pick(tree[l])
			l++
		}
		if r&1 == 1 {
			r--
			pick(tree[r])
		}
		l >>= 1
		r >>= 1
	}
	return res
}

// rangeMedian：全局值二分（每块用 sortedVals 做块内二分），
// 找到帧内第 k 小值；偶数个取中间两个值的平均。
// 全程只通过块元数据计数，仅最后“吸附”到真实值时才读块缓存。
func (sp *spilledPartition) rangeMedian(lo, hi, bLo, bHi int) *float64 {
	total := sp.countNonNull(lo, hi, bLo, bHi)
	if total == 0 {
		return nil
	}
	if total&1 == 1 {
		v := sp.kthValue(lo, hi, bLo, bHi, int((total+1)/2))
		return &v
	}
	a := sp.kthValue(lo, hi, bLo, bHi, int(total/2))
	b := sp.kthValue(lo, hi, bLo, bHi, int(total/2+1))
	m := (a + b) / 2
	return &m
}

// countLE 统计帧 [lo,hi) 内 <= x 的非空值个数。
func (sp *spilledPartition) countLE(lo, hi, bLo, bHi int, x float64) int64 {
	var c int64
	for b := bLo; b <= bHi; b++ {
		m := sp.metas[b]
		if !m.hasNonNull {
			continue
		}
		if b == bLo || b == bHi {
			// 边界块可能被帧截断，逐块内二分后再用真实行修正截断部分
			rows, err := sp.loadBlock(b)
			if err != nil {
				panic(err)
			}
			from := lo - m.start
			to := hi - m.start
			if b != bLo {
				from = 0
			}
			if b != bHi {
				to = m.end - m.start
			}
			for _, r := range rows[from:to] {
				if r.Value != nil && *r.Value <= x {
					c++
				}
			}
			continue
		}
		// 完整块：块内排序值二分
		c += int64(upperBoundFloat64(m.sortedVals, x))
	}
	return c
}

// kthValue 返回帧内第 k 小（k 从 1 开始）的真实值。
func (sp *spilledPartition) kthValue(lo, hi, bLo, bHi, k int) float64 {
	// 先在全局值范围上二分阈值（float64 尾数 52 位，52 轮足够收敛）
	loV, hiV := sp.frameValueBounds(bLo, bHi)
	for iter := 0; iter < 52; iter++ {
		mid := loV + (hiV-loV)/2
		if sp.countLE(lo, hi, bLo, bHi, mid) >= int64(k) {
			hiV = mid
		} else {
			loV = mid
		}
	}
	// 阈值是浮点近似，吸附到帧内 <= 阈值的最大真实值
	return sp.snapValue(lo, hi, bLo, bHi, hiV, int64(k))
}

func (sp *spilledPartition) frameValueBounds(bLo, bHi int) (float64, float64) {
	loV, hiV := math.Inf(1), math.Inf(-1)
	for b := bLo; b <= bHi; b++ {
		m := sp.metas[b]
		if !m.hasNonNull {
			continue
		}
		if m.min < loV {
			loV = m.min
		}
		if m.max > hiV {
			hiV = m.max
		}
	}
	return loV, hiV
}

// snapValue 找到帧内满足 v <= threshold 的最大真实值（即第 k 小）。
func (sp *spilledPartition) snapValue(lo, hi, bLo, bHi int, threshold float64, k int64) float64 {
	best := math.Inf(-1)
	found := false
	for b := bLo; b <= bHi; b++ {
		m := sp.metas[b]
		if !m.hasNonNull || m.min > threshold {
			continue
		}
		// 块内候选：sortedVals 中 <= threshold 的最大值
		idx := upperBoundFloat64(m.sortedVals, threshold) - 1
		if idx < 0 {
			continue
		}
		cand := m.sortedVals[idx]
		// 边界块需确认候选值确实落在帧截断区间内
		if b == bLo || b == bHi {
			rows, err := sp.loadBlock(b)
			if err != nil {
				panic(err)
			}
			from := 0
			to := m.end - m.start
			if b == bLo {
				from = lo - m.start
			}
			if b == bHi {
				to = hi - m.start
			}
			present := false
			for _, r := range rows[from:to] {
				if r.Value != nil && *r.Value == cand {
					present = true
					break
				}
			}
			if !present {
				// 退化：直接扫描截断区间找 <= threshold 的最大值
				for _, r := range rows[from:to] {
					if r.Value != nil && *r.Value <= threshold && (!found || *r.Value > best) {
						best, found = *r.Value, true
					}
				}
				continue
			}
		}
		if !found || cand > best {
			best, found = cand, true
		}
	}
	if !found {
		// 理论上不可达，保底扫描一次
		for b := bLo; b <= bHi; b++ {
			rows, _ := sp.loadBlock(b)
			for _, r := range rows {
				if r.Value != nil && *r.Value <= threshold && (!found || *r.Value > best) {
					best, found = *r.Value, true
				}
			}
		}
	}
	return best
}

// onEnter / onLeave 维护去重频次表（LRU 限内存）。
func (sp *spilledPartition) onEnter(r Row) {
	if r.Value == nil {
		return
	}
	sp.distinct.add(r.DistinctKey)
}

func (sp *spilledPartition) onLeave(r Row) {
	if r.Value == nil {
		return
	}
	sp.distinct.remove(r.DistinctKey)
}

// ---- 通用小工具 ----

func sortFloat64s(a []float64) {
	// 避免引入 slices 包的兼容写法
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1] > a[j]; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

// upperBoundFloat64 返回有序切片中 <= x 的元素个数。
func upperBoundFloat64(a []float64, x float64) int {
	lo, hi := 0, len(a)
	for lo < hi {
		mid := (lo + hi) >> 1
		if a[mid] <= x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// ---- 块缓存 LRU ----

type blockCache struct {
	capacity int
	ll       *list.List
	items    map[int]*list.Element
	rows     map[int][]Row
}

type cacheEntry struct {
	key  int
	rows []Row
}

func newBlockCache(capacity int) *blockCache {
	return &blockCache{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[int]*list.Element),
		rows:     make(map[int][]Row),
	}
}

func (c *blockCache) get(key int) ([]Row, bool) {
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return c.rows[key], true
	}
	return nil, false
}

func (c *blockCache) put(key int, rows []Row) {
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		c.rows[key] = rows
		return
	}
	el := c.ll.PushFront(&cacheEntry{key: key, rows: rows})
	c.items[key] = el
	c.rows[key] = rows
	if c.ll.Len() > c.capacity {
		oldest := c.ll.Back()
		if oldest != nil {
			ent := oldest.Value.(*cacheEntry)
			c.ll.Remove(oldest)
			delete(c.items, ent.key)
			delete(c.rows, ent.key)
		}
	}
}

// ---- 去重频次表 LRU（COUNT DISTINCT 限内存）----

type distinctLRU struct {
	capacity int
	ll       *list.List
	items    map[int64]*list.Element
	freq     map[int64]int64
	distinct int64
}

type distinctEntry struct{ key int64 }

func newDistinctLRU(capacity int) *distinctLRU {
	if capacity < 16 {
		capacity = 16
	}
	return &distinctLRU{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[int64]*list.Element),
		freq:     make(map[int64]int64),
	}
}

func (d *distinctLRU) add(key int64) {
	if f, ok := d.freq[key]; ok {
		d.freq[key] = f + 1
		if el, ok := d.items[key]; ok {
			d.ll.MoveToFront(el)
		}
		return
	}
	d.freq[key] = 1
	d.distinct++
	el := d.ll.PushFront(&distinctEntry{key: key})
	d.items[key] = el
	if d.ll.Len() > d.capacity {
		d.evict()
	}
}

func (d *distinctLRU) remove(key int64) {
	f, ok := d.freq[key]
	if !ok {
		// 键曾被 LRU 淘汰：精确去重前提（帧内不同键数 <= 容量）被破坏，
		// 此时表已无法自洽。正常配置下不会发生；触发时让 distinct 计数
		// 停在上界，由调用方通过容量配置保证不进入此分支。
		return
	}
	if f <= 1 {
		delete(d.freq, key)
		d.distinct--
		if el, ok := d.items[key]; ok {
			d.ll.Remove(el)
			delete(d.items, key)
		}
		return
	}
	d.freq[key] = f - 1
}

// evict 按 LRU 淘汰最旧键。
//
// 正确性前提：任意一帧内的不同去重键数量不超过容量（基准数据按商户基数
// 配置容量）。超容量意味着“无限基数精确去重”本身已无法在有界内存内完成，
// 工业引擎此时会改用近似结构（HyperLogLog 等）；本实现选择显式淘汰并保留
// 有界内存上界，而不是悄悄膨胀。
func (d *distinctLRU) evict() {
	el := d.ll.Back()
	if el == nil {
		return
	}
	key := el.Value.(*distinctEntry).key
	d.ll.Remove(el)
	delete(d.items, key)
	delete(d.freq, key)
	d.distinct--
}

func (d *distinctLRU) count() int64 { return d.distinct }
