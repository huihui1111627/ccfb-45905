package bench

import (
	"windowbench/internal/window"
)

// TraceRow 是动画里的一行数据。
type TraceRow struct {
	ID          int64    `json:"id"`
	OrderKey    *float64 `json:"orderKey"`
	Value       *float64 `json:"value"`
	DistinctKey int64    `json:"distinctKey"`
}

// TraceFrame 是动画里一帧的状态。
type TraceFrame struct {
	RowIndex  int        `json:"rowIndex"`
	Lo        int        `json:"lo"`
	Hi        int        `json:"hi"` // 半开
	PeerGroup [2]int     `json:"peerGroup"`
	Vals      []*float64 `json:"vals"`
}

// Trace 是一次完整的窗口滑动轨迹。
type Trace struct {
	Name      string           `json:"name"`
	Mode      string           `json:"mode"`
	Kinds     []string         `json:"kinds"`
	Rows      []TraceRow       `json:"rows"`
	Frames    []TraceFrame     `json:"frames"`
	Frame     window.FrameSpec `json:"-"`
	Order     window.OrderSpec `json:"-"`
	FrameDesc string           `json:"frameDesc"`
	NullNote  string           `json:"nullNote"`
}

// BuildTrace 在一个小分区上逐行记录帧边界与两套实现的聚合值。
// 动画同时高亮当前行、对等组和帧覆盖范围。
func BuildTrace(rows []window.Row, name string, fs window.FrameSpec, spec window.OrderSpec, kinds []window.AggKind) Trace {
	parts := window.GroupForTrace(rows)
	part := parts[0]
	o := window.SortForTrace(part, spec)

	inc, _ := window.RunIncremental(part, fs, spec, kinds)
	indexByID := map[int64]int{}
	for i, r := range inc.Rows {
		indexByID[r.RowID] = i
	}

	tr := Trace{
		Name:      name,
		Mode:      fs.Mode.String(),
		Frame:     fs,
		Order:     spec,
		FrameDesc: describeFrame(fs),
		NullNote:  "NULL 排序键行自成对等组；非 UNBOUNDED 的 RANGE 帧不跨出 NULL 对等组",
	}
	for _, k := range kinds {
		tr.Kinds = append(tr.Kinds, k.String())
	}
	for _, r := range o {
		tr.Rows = append(tr.Rows, TraceRow{
			ID: r.ID, OrderKey: r.OrderKey, Value: r.Value, DistinctKey: r.DistinctKey,
		})
	}
	ordered := window.NewOrderedForTrace(o, spec)
	for i := range o {
		lo, hi := window.ResolveFrame(ordered, fs, i)
		pLo, pHi := window.PeerRangeForTrace(ordered, i)
		outIdx := indexByID[o[i].ID]
		tr.Frames = append(tr.Frames, TraceFrame{
			RowIndex: i, Lo: lo, Hi: hi, PeerGroup: [2]int{pLo, pHi},
			Vals: inc.Rows[outIdx].Vals,
		})
	}
	return tr
}

func describeFrame(fs window.FrameSpec) string {
	b := func(b window.Bound) string {
		switch b.Kind {
		case window.UnboundedPreceding:
			return "UNBOUNDED PRECEDING"
		case window.UnboundedFollowing:
			return "UNBOUNDED FOLLOWING"
		case window.CurrentRow:
			return "CURRENT ROW"
		case window.OffsetPreceding:
			if fs.Mode == window.Rows {
				return itoa(b.RowOffset) + " PRECEDING"
			}
			return floatStr(b.ValOffset) + " PRECEDING"
		case window.OffsetFollowing:
			if fs.Mode == window.Rows {
				return itoa(b.RowOffset) + " FOLLOWING"
			}
			return floatStr(b.ValOffset) + " FOLLOWING"
		}
		return "?"
	}
	return fs.Mode.String() + " BETWEEN " + b(fs.Start) + " AND " + b(fs.End)
}

func floatStr(f float64) string {
	return itoa(int(f))
}

// DemoTraces 构造页面动画用的四条对照轨迹。
func DemoTraces() []Trace {
	rows := window.EdgeDatasetForTrace()
	kinds := []window.AggKind{window.Sum, window.Count, window.Min, window.Max, window.Median, window.CountDistinct}
	cur := window.Bound{Kind: window.CurrentRow}
	up := window.Bound{Kind: window.UnboundedPreceding}
	uf := window.Bound{Kind: window.UnboundedFollowing}
	return []Trace{
		BuildTrace(rows, "ROWS 滑动窗口：3 PRECEDING .. 1 FOLLOWING",
			window.FrameSpec{Mode: window.Rows,
				Start: window.Bound{Kind: window.OffsetPreceding, RowOffset: 3},
				End:   window.Bound{Kind: window.OffsetFollowing, RowOffset: 1}},
			window.OrderSpec{Nulls: window.NullsLast}, kinds),
		BuildTrace(rows, "RANGE 值窗口：15 PRECEDING .. CURRENT ROW（对等组整体进出）",
			window.FrameSpec{Mode: window.Range,
				Start: window.Bound{Kind: window.OffsetPreceding, ValOffset: 15},
				End:   cur},
			window.OrderSpec{Nulls: window.NullsLast}, kinds),
		BuildTrace(rows, "RANGE 仅对等组：CURRENT ROW .. CURRENT ROW",
			window.FrameSpec{Mode: window.Range, Start: cur, End: cur},
			window.OrderSpec{Nulls: window.NullsLast}, kinds),
		BuildTrace(rows, "ROWS 累计：UNBOUNDED PRECEDING .. CURRENT ROW",
			window.FrameSpec{Mode: window.Rows, Start: up, End: cur},
			window.OrderSpec{Nulls: window.NullsLast}, kinds),
		BuildTrace(rows, "ROWS 全分区帧（窗口比分区大的夹断）",
			window.FrameSpec{Mode: window.Rows, Start: up, End: uf},
			window.OrderSpec{Nulls: window.NullsLast}, kinds),
	}
}
