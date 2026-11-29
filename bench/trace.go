package bench

import (
	"windowop"
)

// TraceRow 动画用的一行数据。
type TraceRow struct {
	Pos        int                `json:"pos"`
	ID         int64              `json:"id"`
	OrderKey   float64            `json:"order_key"`
	KeyNull    bool               `json:"key_null"`
	Value      float64            `json:"value"`
	ValueNull  bool               `json:"value_null"`
	Merchant   int64              `json:"merchant"`
	FrameStart int                `json:"frame_start"`
	FrameEnd   int                `json:"frame_end"`
	Aggs       map[string]float64 `json:"aggs"`
	AggNull    map[string]bool    `json:"agg_null"`
}

// TraceStep 一帧的滑动状态。
type TraceStep struct {
	CurrentPos int        `json:"current_pos"`
	FrameStart int        `json:"frame_start"`
	FrameEnd   int        `json:"frame_end"`
	Rows       []TraceRow `json:"rows"`
}

// TraceSpec 动画请求规格。
type TraceSpec struct {
	FrameType string  `json:"frame_type"` // rows / range
	StartKind string  `json:"start_kind"`
	EndKind   string  `json:"end_kind"`
	Offset    float64 `json:"offset"`
	Direction string  `json:"direction"` // asc / desc
	Nulls     string  `json:"nulls"`     // first / last
	Rows      int     `json:"rows"`
}

func boundKind(s string) windowop.BoundKind {
	switch s {
	case "unbounded_preceding":
		return windowop.UnboundedPreceding
	case "preceding":
		return windowop.Preceding
	case "current_row":
		return windowop.CurrentRow
	case "following":
		return windowop.Following
	case "unbounded_following":
		return windowop.UnboundedFollowing
	}
	return windowop.CurrentRow
}

// BuildTrace 生成一个带同时间戳和 NULL 的小分区，跑增量引擎，返回逐帧轨迹。
func BuildTrace(spec TraceSpec) (steps []TraceStep, order windowop.OrderSpec, frame windowop.FrameSpec, err error) {
	order = windowop.OrderSpec{Dir: windowop.ASC, Nulls: windowop.NullsLast}
	if spec.Direction == "desc" {
		order.Dir = windowop.DESC
	}
	if spec.Nulls == "first" {
		order.Nulls = windowop.NullsFirst
	}
	frame = windowop.FrameSpec{
		Type:  windowop.RowsFrame,
		Start: windowop.FrameBound{Kind: boundKind(spec.StartKind), Offset: spec.Offset},
		End:   windowop.FrameBound{Kind: boundKind(spec.EndKind), Offset: spec.Offset},
	}
	if spec.FrameType == "range" {
		frame.Type = windowop.RangeFrame
	}
	if e := windowop.ValidateFrame(frame); e != nil {
		return nil, order, frame, e
	}

	n := spec.Rows
	if n <= 0 || n > 500 {
		n = 40
	}
	gen := windowop.GenSpec{
		SmallPartitions: 1, SmallMinRows: n, SmallMaxRows: n,
		TieRatio: 0.45, NullKeyRatio: 0.1, NullValueRatio: 0.12,
		DistinctMerchants: 8, TimeSpan: n / 2, Seed: 2026,
	}
	rows := windowop.Generate(gen)
	results, _, e := windowop.IncrementalEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
	if e != nil {
		return nil, order, frame, e
	}
	// 重新排序输入，拿到每行的稳定排序位置。
	groups := map[int][]windowop.Row{}
	sorted := make([]windowop.Row, 0, len(rows))
	for _, r := range rows {
		groups[r.Partition] = append(groups[r.Partition], r)
	}
	for pid := range groups {
		sorted = append(sorted, windowop.SortRows(groups[pid], order)...)
	}
	byID := map[int64]windowop.RowResult{}
	for _, r := range results {
		byID[r.Row.ID] = r
	}

	baseRows := make([]TraceRow, len(sorted))
	for pos, r := range sorted {
		tr := TraceRow{
			Pos: pos, ID: r.ID, OrderKey: r.OrderKey, KeyNull: r.KeyNull,
			Value: r.Value.F, ValueNull: !r.Value.Valid, Merchant: r.Merchant,
			Aggs: map[string]float64{}, AggNull: map[string]bool{},
		}
		baseRows[pos] = tr
	}

	for i := range sorted {
		rr := byID[sorted[i].ID]
		stepRows := make([]TraceRow, len(sorted))
		for pos, r := range sorted {
			res := byID[r.ID]
			tr := baseRows[pos]
			tr.FrameStart = res.FrameStart
			tr.FrameEnd = res.FrameEnd
			for _, k := range windowop.AllAggKinds {
				v := res.Aggs[k]
				tr.Aggs[string(k)] = v.F
				tr.AggNull[string(k)] = !v.Valid
			}
			stepRows[pos] = tr
		}
		steps = append(steps, TraceStep{
			CurrentPos: i, FrameStart: rr.FrameStart, FrameEnd: rr.FrameEnd, Rows: stepRows,
		})
	}
	return steps, order, frame, nil
}
