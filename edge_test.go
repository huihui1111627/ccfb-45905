package windowop

import "testing"

func mkRow(id int64, part int, key float64, keyNull bool, val float64, valNull bool, merch int64) Row {
	r := Row{ID: id, Partition: part, OrderKey: key, KeyNull: keyNull, Merchant: merch}
	if !valNull {
		r.Value = NullFloat64{F: val, Valid: true}
	}
	return r
}

// 同值行 peer 语义：RANGE CURRENT ROW 必须包含同键全部行，ROWS CURRENT ROW 只含当前行。
func TestTiePeerSemantics(t *testing.T) {
	// 排序键全部相同，值分别 1..5。
	rows := []Row{
		mkRow(0, 0, 10, false, 1, false, 1),
		mkRow(1, 0, 10, false, 2, false, 1),
		mkRow(2, 0, 10, false, 3, false, 2),
		mkRow(3, 0, 10, false, 4, false, 2),
		mkRow(4, 0, 10, false, 5, false, 3),
	}
	order := OrderSpec{ASC, NullsLast}

	rangeFrame := FrameSpec{RangeFrame,
		FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}}
	ref, _, _ := RefEngine{}.Run(rows, rangeFrame, order, []AggKind{AggSum, AggCountDistinct}, 0)
	inc, _, _ := IncrementalEngine{}.Run(rows, rangeFrame, order, []AggKind{AggSum, AggCountDistinct}, 0)
	for _, r := range inc {
		// 所有行互为 peer：RANGE 帧始终覆盖整个分区。
		if r.FrameStart != 0 || r.FrameEnd != 4 {
			t.Fatalf("RANGE CURRENT ROW should include whole peer group, got [%d,%d]", r.FrameStart, r.FrameEnd)
		}
		if r.Aggs[AggSum].F != 15 {
			t.Fatalf("peer sum = %v, want 15", r.Aggs[AggSum])
		}
		if r.Aggs[AggCountDistinct].F != 3 {
			t.Fatalf("peer distinct = %v, want 3", r.Aggs[AggCountDistinct])
		}
	}
	if diff := compareResults(t, rangeFrame, order, 0, ref, inc); diff != "" {
		t.Fatal(diff)
	}

	rowsFrame := FrameSpec{RowsFrame,
		FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}}
	inc2, _, _ := IncrementalEngine{}.Run(rows, rowsFrame, order, []AggKind{AggSum}, 0)
	// ROWS 下同值行按原始 ID 排序，逐行累计。
	want := []float64{1, 3, 6, 10, 15}
	for i, r := range inc2 {
		if r.Aggs[AggSum].F != want[i] {
			t.Fatalf("ROWS cumulative sum row %d = %v, want %v", i, r.Aggs[AggSum], want[i])
		}
	}
}

// 排序键 NULL：RANGE 帧只含当前行；NULL 排序位置按 NULLS FIRST/LAST。
func TestNullOrderKeys(t *testing.T) {
	rows := []Row{
		mkRow(0, 0, 5, false, 10, false, 1),
		mkRow(1, 0, 0, true, 20, false, 1),
		mkRow(2, 0, 8, false, 30, false, 2),
		mkRow(3, 0, 0, true, 40, false, 2),
	}
	frame := FrameSpec{RangeFrame,
		FrameBound{Kind: Preceding, Offset: 100}, FrameBound{Kind: Following, Offset: 100}}
	for _, order := range orderTemplates() {
		ref, _, _ := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		inc, _, _ := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if diff := compareResults(t, frame, order, 0, ref, inc); diff != "" {
			t.Fatal(diff)
		}
		for _, r := range inc {
			if r.Row.KeyNull && (r.FrameStart != r.FrameEnd) {
				t.Fatalf("NULL key RANGE frame must contain only current row, got [%d,%d]",
					r.FrameStart, r.FrameEnd)
			}
		}
	}
}

// 度量值全 NULL / 部分 NULL 的聚合返回。
func TestNullValues(t *testing.T) {
	rows := []Row{
		mkRow(0, 0, 1, false, 0, true, -1),
		mkRow(1, 0, 2, false, 0, true, -1),
		mkRow(2, 0, 3, false, 0, true, 5),
	}
	frame := FrameSpec{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: UnboundedFollowing}}
	order := OrderSpec{ASC, NullsLast}
	inc, _, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := inc[2]
	if r.Aggs[AggCount].F != 0 {
		t.Fatalf("count over all-null values = %v, want 0", r.Aggs[AggCount])
	}
	if r.Aggs[AggSum].Valid || r.Aggs[AggAvg].Valid || r.Aggs[AggMax].Valid || r.Aggs[AggMin].Valid || r.Aggs[AggMedian].Valid {
		t.Fatalf("aggregates over all-null values must be NULL, got %+v", r.Aggs)
	}
	if r.Aggs[AggCountDistinct].F != 1 { // 只有 id=2 的商户非 NULL
		t.Fatalf("distinct ignoring null merchants = %v, want 1", r.Aggs[AggCountDistinct])
	}
	ref, _, _ := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
	if diff := compareResults(t, frame, order, 0, ref, inc); diff != "" {
		t.Fatal(diff)
	}
}

// 窗口大于分区：所有边界都被钳制在分区内，不越界。
func TestFrameLargerThanPartition(t *testing.T) {
	rows := GenerateSmall(2, 20, 0.3, 0.05, 0.1, 55)
	for _, frame := range []FrameSpec{
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 10000}, FrameBound{Kind: Following, Offset: 10000}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 1e12}, FrameBound{Kind: Following, Offset: 1e12}},
	} {
		for _, order := range orderTemplates() {
			ref, _, _ := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
			inc, _, _ := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
			if diff := compareResults(t, frame, order, 0, ref, inc); diff != "" {
				t.Fatal(diff)
			}
			if frame.Type == RowsFrame {
				// ROWS：帧大于分区时每行都被钳制为整个分区。
				for _, r := range inc {
					partRows := countPartition(rows, r.Row.Partition)
					if r.FrameStart != 0 || r.FrameEnd != partRows-1 {
						t.Fatalf("oversized ROWS frame not clamped: [%d,%d], partition rows=%d",
							r.FrameStart, r.FrameEnd, partRows)
					}
				}
			} else {
				// RANGE：非 NULL 键行的帧钳制为整个非空键区间；NULL 键行帧只含自身。
				groups := partitionAndSort(rows, order)
				for pid, sorted := range groups {
					ns, ne := nullRegion(sorted, order)
					_ = pid
					for idx, r := range sorted {
						got := findResult(inc, r.ID)
						if r.KeyNull {
							if got.FrameStart != idx || got.FrameEnd != idx {
								t.Fatalf("NULL-key RANGE frame must be self-only: [%d,%d]",
									got.FrameStart, got.FrameEnd)
							}
							continue
						}
						wantLo, wantHi := 0, len(sorted)-1
						if order.Nulls == NullsFirst {
							wantLo = ne
						} else {
							wantHi = ns - 1
						}
						if got.FrameStart != wantLo || got.FrameEnd != wantHi {
							t.Fatalf("oversized RANGE frame not clamped to key region: got [%d,%d], want [%d,%d]",
								got.FrameStart, got.FrameEnd, wantLo, wantHi)
						}
					}
				}
			}
		}
	}
}

func findResult(rs []RowResult, id int64) RowResult {
	for _, r := range rs {
		if r.Row.ID == id {
			return r
		}
	}
	return RowResult{FrameStart: -999, FrameEnd: -999}
}

func countPartition(rows []Row, pid int) int {
	n := 0
	for _, r := range rows {
		if r.Partition == pid {
			n++
		}
	}
	return n
}

// 空帧：FOLLOWING..FOLLOWING 越过分区尾、或 PRECEDING..PRECEDING 越过分区头时结果为空。
func TestEmptyFrames(t *testing.T) {
	rows := GenerateSmall(1, 15, 0.2, 0, 0.1, 77)
	frames := []FrameSpec{
		{RowsFrame, FrameBound{Kind: Following, Offset: 5}, FrameBound{Kind: Following, Offset: 8}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 8}, FrameBound{Kind: Preceding, Offset: 5}},
		{RangeFrame, FrameBound{Kind: Following, Offset: 1e9}, FrameBound{Kind: Following, Offset: 2e9}},
	}
	order := OrderSpec{ASC, NullsLast}
	for _, frame := range frames {
		ref, _, _ := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		inc, _, _ := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if diff := compareResults(t, frame, order, 0, ref, inc); diff != "" {
			t.Fatal(diff)
		}
		// 至少应出现过空帧。
		hasEmpty := false
		for _, r := range inc {
			if r.FrameStart == -1 {
				hasEmpty = true
				if r.Aggs[AggCount].F != 0 || r.Aggs[AggCountDistinct].F != 0 {
					t.Fatal("empty frame count must be 0")
				}
				if r.Aggs[AggSum].Valid {
					t.Fatal("empty frame sum must be NULL")
				}
			}
		}
		if !hasEmpty {
			t.Fatalf("frame %s..%s expected some empty frames", frame.Start.Kind, frame.End.Kind)
		}
	}
}

// 手工中位数：偶数行取中间两值平均。
func TestMedianHandComputed(t *testing.T) {
	rows := []Row{
		mkRow(0, 0, 1, false, 100, false, 1),
		mkRow(1, 0, 2, false, 5, false, 1),
		mkRow(2, 0, 3, false, 50, false, 2),
		mkRow(3, 0, 4, false, 10, false, 2),
	}
	frame := FrameSpec{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: UnboundedFollowing}}
	order := OrderSpec{ASC, NullsLast}
	inc, _, _ := IncrementalEngine{}.Run(rows, frame, order, []AggKind{AggMedian, AggMin, AggMax}, 0)
	r := inc[0]
	if r.Aggs[AggMedian].F != 30 { // (10+50)/2
		t.Fatalf("median = %v, want 30", r.Aggs[AggMedian])
	}
	if r.Aggs[AggMin].F != 5 || r.Aggs[AggMax].F != 100 {
		t.Fatalf("min/max wrong: %+v", r.Aggs)
	}
}

// 非法帧定义必须被两个引擎同时拒绝。
func TestInvalidFramesRejected(t *testing.T) {
	bad := []FrameSpec{
		{RowsFrame, FrameBound{Kind: Following, Offset: 5}, FrameBound{Kind: Preceding, Offset: 2}},
		{RowsFrame, FrameBound{Kind: CurrentRow}, FrameBound{Kind: Preceding, Offset: 1}},
		{RowsFrame, FrameBound{Kind: UnboundedFollowing}, FrameBound{Kind: CurrentRow}},
		{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: UnboundedPreceding}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 1.5}, FrameBound{Kind: CurrentRow}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: -1}, FrameBound{Kind: CurrentRow}},
	}
	for _, f := range bad {
		if ValidateFrame(f) == nil {
			t.Fatalf("frame should be invalid: %+v", f)
		}
		if _, _, err := (RefEngine{}).Run(nil, f, OrderSpec{}, nil, 0); err == nil {
			t.Fatalf("ref should reject %+v", f)
		}
		if _, _, err := (IncrementalEngine{}).Run(nil, f, OrderSpec{}, nil, 0); err == nil {
			t.Fatalf("inc should reject %+v", f)
		}
	}
}

// 空输入与单分区单元素。
func TestTinyInputs(t *testing.T) {
	frame := FrameSpec{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}}
	order := OrderSpec{ASC, NullsLast}
	cases := [][]Row{
		nil,
		{mkRow(0, 0, 1, false, 7, false, 1)},
	}
	for _, rows := range cases {
		ref, _, err := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if err != nil {
			t.Fatal(err)
		}
		inc, _, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(ref) != len(inc) || len(inc) != len(rows) {
			t.Fatal("tiny input length mismatch")
		}
		if len(rows) == 1 && inc[0].Aggs[AggSum].F != 7 {
			t.Fatalf("single row sum = %v", inc[0].Aggs[AggSum])
		}
	}
}
