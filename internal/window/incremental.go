package window

import (
	"math"
	"strconv"
	"unsafe"
)

// RunIncremental 是增量执行算子。
//
// 关键性质：ROWS 与 RANGE 帧的左右边界都随当前行单调不减，
// 因此 [lo, hi) 只需要两个指针向前滑动，每行只处理“进入/离开帧”的行，
// 总移动量是 O(n)。聚合分两类维护：
//
//   - 可减聚合（SUM/COUNT/COUNT(*)/AVG/COUNT DISTINCT）：
//     维护标量或频次表，滑入加、滑出减；
//   - 不可减聚合（MIN/MAX/MEDIAN）：维护一棵压缩值域计数线段树，
//     增删一个值 O(log V)，极值与分位数都从树上取。
//
// 总复杂度 O(n log V)，V 为分区内不同值数量；不使用树的聚合路径为 O(n)。
func RunIncremental(rows []Row, fs FrameSpec, spec OrderSpec, kinds []AggKind) (*Output, RunStats) {
	if err := fs.Validate(); err != nil {
		panic(err)
	}
	parts := groupPartitions(rows)
	out := make([]ResultRow, len(rows))
	idxByID := make(map[int64]int, len(rows))
	for i, r := range rows {
		idxByID[r.ID] = i
	}

	stats := RunStats{Mode: "incremental", Rows: len(rows), Partitions: len(parts)}
	var stateBytes int64

	for _, part := range parts {
		o := sortPartition(part, spec)
		n := len(o.rows)
		agg := newAggState(o, kinds)
		stateBytes += agg.stateBytes()

		lo, hi := 0, 0 // 当前帧为 o.rows[lo:hi)，初始为空窗
		for i := 0; i < n; i++ {
			newLo, newHi := ResolveFrame(o, fs, i)
			// 边界单调不减。注意第一条帧可能不从 0 开始（如 5 FOLLOWING），
			// 空窗时 lo=hi=0，逐格滑动会把帧外的 0..newLo-1 误加入状态，
			// 因此这里按区间成批增删，而不是靠指针从 0 走到目标位置。
			if i == 0 {
				for k := newLo; k < newHi; k++ {
					agg.add(o.rows[k])
				}
			} else {
				for ; lo < newLo; lo++ {
					agg.remove(o.rows[lo])
				}
				for ; hi < newHi; hi++ {
					agg.add(o.rows[hi])
				}
			}
			lo, hi = newLo, newHi

			vals := agg.snapshot(kinds)
			out[idxByID[o.rows[i].ID]] = ResultRow{RowID: o.rows[i].ID, Vals: vals}
		}
		stats.TreeNodes += agg.treeNodes()
		if d := agg.distinctCap(); d > stats.DistinctKeys {
			stats.DistinctKeys = d
		}
	}
	stats.StateBytes = stateBytes
	return &Output{Kinds: kinds, Rows: out}, stats
}

// aggState 是单个分区的滑动帧状态。
type aggState struct {
	kinds []AggKind

	tree *CountTree // MIN/MAX/MEDIAN 共用

	sum       float64
	count     int64 // 非 NULL 值计数（COUNT/AVG）
	countRows int64 // 帧内全部行数（COUNT(*)）
	freq      map[int64]int64
	distinct  int64
}

func newAggState(o ordered, kinds []AggKind) *aggState {
	s := &aggState{kinds: kinds, freq: make(map[int64]int64)}
	needTree := false
	for _, k := range kinds {
		if k == Min || k == Max || k == Median {
			needTree = true
		}
	}
	if needTree {
		vals := make([]float64, 0, len(o.rows))
		for _, r := range o.rows {
			if r.Value != nil {
				vals = append(vals, *r.Value)
			}
		}
		s.tree = NewCountTree(vals)
	}
	return s
}

func (s *aggState) add(r Row) {
	s.countRows++
	if r.Value == nil {
		return
	}
	v := *r.Value
	s.sum += v
	s.count++
	if s.tree != nil {
		s.tree.Add(v)
	}
	c := s.freq[r.DistinctKey]
	if c == 0 {
		s.distinct++
	}
	s.freq[r.DistinctKey] = c + 1
}

func (s *aggState) remove(r Row) {
	s.countRows--
	if r.Value == nil {
		return
	}
	v := *r.Value
	s.sum -= v
	s.count--
	if s.tree != nil {
		s.tree.Remove(v)
	}
	c := s.freq[r.DistinctKey]
	if c == 1 {
		delete(s.freq, r.DistinctKey)
		s.distinct--
	} else {
		s.freq[r.DistinctKey] = c - 1
	}
}

func (s *aggState) snapshot(kinds []AggKind) []*float64 {
	vals := make([]*float64, len(kinds))
	for j, k := range kinds {
		switch k {
		case Sum:
			if s.count == 0 {
				vals[j] = nil
			} else {
				v := s.sum
				vals[j] = &v
			}
		case Count:
			c := float64(s.count)
			vals[j] = &c
		case CountRows:
			c := float64(s.countRows)
			vals[j] = &c
		case Avg:
			if s.count == 0 {
				vals[j] = nil
			} else {
				v := s.sum / float64(s.count)
				vals[j] = &v
			}
		case Min:
			vals[j] = s.tree.Min()
		case Max:
			vals[j] = s.tree.Max()
		case Median:
			vals[j] = s.tree.Median()
		case CountDistinct:
			if s.count == 0 {
				z := 0.0
				vals[j] = &z
			} else {
				d := float64(s.distinct)
				vals[j] = &d
			}
		}
	}
	return vals
}

func (s *aggState) treeNodes() int {
	if s.tree == nil {
		return 0
	}
	return len(s.tree.cnt)
}

func (s *aggState) distinctCap() int { return len(s.freq) }

// stateBytes 估算算子状态自身占用（不含输入输出）：
// 线段树数组、去重频次表，以及各标量。
func (s *aggState) stateBytes() int64 {
	var b int64
	if s.tree != nil {
		b += int64(cap(s.tree.cnt)) * int64(unsafe.Sizeof(int32(0)))
		b += int64(cap(s.tree.values)) * int64(unsafe.Sizeof(float64(0)))
	}
	// map 估算：每键约 64 字节（桶+键值对的粗略上界）
	b += int64(len(s.freq)) * 64
	b += int64(unsafe.Sizeof(*s))
	return b
}

// ApproxEq 比较两套输出是否逐行一致。
// 整数语义的聚合（COUNT 类）要求精确相等；浮点聚合用相对+绝对容差，
// 因为不同累加顺序会产生正常的浮点末位差异。
func ApproxEq(a, b *Output) (bool, string) {
	if len(a.Rows) != len(b.Rows) {
		return false, "输出行数不同"
	}
	const relTol, absTol = 1e-9, 1e-9
	for i := range a.Rows {
		ra, rb := a.Rows[i], b.Rows[i]
		if ra.RowID != rb.RowID || len(ra.Vals) != len(rb.Vals) {
			return false, "行号或聚合列数不一致"
		}
		for j := range ra.Vals {
			x, y := ra.Vals[j], rb.Vals[j]
			if x == nil || y == nil {
				if x != y {
					return false, mismatchMsg(ra.RowID, a.Kinds[j], x, y)
				}
				continue
			}
			if a.Kinds[j] == Count || a.Kinds[j] == CountRows || a.Kinds[j] == CountDistinct {
				if *x != *y {
					return false, mismatchMsg(ra.RowID, a.Kinds[j], x, y)
				}
				continue
			}
			if math.Abs(*x-*y) > absTol+relTol*math.Max(math.Abs(*x), math.Abs(*y)) {
				return false, mismatchMsg(ra.RowID, a.Kinds[j], x, y)
			}
		}
	}
	return true, ""
}

func mismatchMsg(rowID int64, kind AggKind, x, y *float64) string {
	xs, ys := "NULL", "NULL"
	if x != nil {
		xs = formatFloat(*x)
	}
	if y != nil {
		ys = formatFloat(*y)
	}
	return "行 " + itoa(rowID) + " 聚合 " + kind.String() + " 不一致: " + xs + " != " + ys
}

func itoa(i int64) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	p := len(buf)
	for i > 0 {
		p--
		buf[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		buf[p] = '-'
	}
	return string(buf[p:])
}

func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}
