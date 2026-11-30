package window

import "sort"

// RunNaive 是参考实现：对每一行重新解析帧并扫描整个帧重算全部聚合，
// 不做任何增量状态复用，复杂度 O(n·w)，w 为平均帧宽。
// 它独立于增量实现的数据结构，是差分测试的“标准答案”。
func RunNaive(rows []Row, fs FrameSpec, spec OrderSpec, kinds []AggKind) *Output {
	if err := fs.Validate(); err != nil {
		panic(err)
	}
	parts := groupPartitions(rows)
	out := make([]ResultRow, len(rows))
	idxByID := make(map[int64]int, len(rows))
	for i, r := range rows {
		idxByID[r.ID] = i
	}

	for _, part := range parts {
		o := sortPartition(part, spec)
		for i := range o.rows {
			lo, hi := ResolveFrame(o, fs, i)
			vals := make([]*float64, len(kinds))
			for j, k := range kinds {
				vals[j] = naiveAgg(o.rows[lo:hi], k)
			}
			out[idxByID[o.rows[i].ID]] = ResultRow{RowID: o.rows[i].ID, Vals: vals}
		}
	}
	return &Output{Kinds: kinds, Rows: out}
}

// naiveAgg 扫描一整个帧，独立计算一个聚合。
func naiveAgg(frame []Row, kind AggKind) *float64 {
	switch kind {
	case CountRows:
		c := float64(len(frame))
		return &c
	case Count:
		c := 0
		for _, r := range frame {
			if r.Value != nil {
				c++
			}
		}
		f := float64(c)
		return &f
	case CountDistinct:
		seen := make(map[int64]struct{})
		for _, r := range frame {
			if r.Value != nil {
				seen[r.DistinctKey] = struct{}{}
			}
		}
		f := float64(len(seen))
		return &f
	case Sum:
		var s float64
		any := false
		for _, r := range frame {
			if r.Value != nil {
				s += *r.Value
				any = true
			}
		}
		if !any {
			return nil
		}
		return &s
	case Avg:
		var s float64
		c := 0
		for _, r := range frame {
			if r.Value != nil {
				s += *r.Value
				c++
			}
		}
		if c == 0 {
			return nil
		}
		a := s / float64(c)
		return &a
	case Min:
		var m float64
		any := false
		for _, r := range frame {
			if r.Value != nil && (!any || *r.Value < m) {
				m = *r.Value
				any = true
			}
		}
		if !any {
			return nil
		}
		return &m
	case Max:
		var m float64
		any := false
		for _, r := range frame {
			if r.Value != nil && (!any || *r.Value > m) {
				m = *r.Value
				any = true
			}
		}
		if !any {
			return nil
		}
		return &m
	case Median:
		var vals []float64
		for _, r := range frame {
			if r.Value != nil {
				vals = append(vals, *r.Value)
			}
		}
		if len(vals) == 0 {
			return nil
		}
		// 参考实现不做任何状态复用，但用标准排序保持 O(w log w)，
		// 使全分区帧等大窗口场景可在合理时间内跑完
		sort.Float64s(vals)
		var med float64
		if len(vals)&1 == 1 {
			med = vals[len(vals)/2]
		} else {
			med = (vals[len(vals)/2-1] + vals[len(vals)/2]) / 2
		}
		return &med
	}
	return nil
}

// groupPartitions 按分区号分组，保持组内行的输入相对顺序。
func groupPartitions(rows []Row) [][]Row {
	order := make([]int64, 0)
	groups := make(map[int64][]Row)
	for _, r := range rows {
		if _, ok := groups[r.PartitionID]; !ok {
			order = append(order, r.PartitionID)
		}
		groups[r.PartitionID] = append(groups[r.PartitionID], r)
	}
	out := make([][]Row, 0, len(order))
	for _, id := range order {
		out = append(out, groups[id])
	}
	return out
}
