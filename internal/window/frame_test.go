package window

import (
	"testing"
)

func fp(v float64) *float64 { return &v }

func edgePartition() ordered {
	// 键：10,10,10,20,20,30,NULL,NULL，升序 NULLS LAST
	rows := []Row{
		{ID: 1, OrderKey: fp(10)}, {ID: 2, OrderKey: fp(10)}, {ID: 3, OrderKey: fp(10)},
		{ID: 4, OrderKey: fp(20)}, {ID: 5, OrderKey: fp(20)},
		{ID: 6, OrderKey: fp(30)},
		{ID: 7, OrderKey: nil}, {ID: 8, OrderKey: nil},
	}
	return sortPartition(rows, OrderSpec{Nulls: NullsLast})
}

func TestRowsFrame(t *testing.T) {
	o := edgePartition()
	fs := FrameSpec{
		Mode:  Rows,
		Start: Bound{Kind: OffsetPreceding, RowOffset: 2},
		End:   Bound{Kind: OffsetFollowing, RowOffset: 1},
	}
	// 帧为闭区间 [i-2, i+1]，输出半开 [lo,hi)，所以终点下标是 i+2
	cases := map[int][2]int{
		0: {0, 2},
		1: {0, 3},
		2: {0, 4},
		5: {3, 7}, // 起点 5-2=3；终点半开 5+1+1=7
		7: {5, 8}, // 终点越界夹到 n
	}
	for i, want := range cases {
		lo, hi := ResolveFrame(o, fs, i)
		if lo != want[0] || hi != want[1] {
			t.Errorf("i=%d ROWS 帧 = [%d,%d), 期望 [%d,%d)", i, lo, hi, want[0], want[1])
		}
	}
}

func TestRangeCurrentRowPeerGroup(t *testing.T) {
	o := edgePartition()
	fs := FrameSpec{Mode: Range, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: CurrentRow}}
	cases := map[int][2]int{
		0: {0, 3}, // 键 10 的对等组
		1: {0, 3},
		2: {0, 3},
		3: {3, 5}, // 键 20 的对等组
		4: {3, 5},
		5: {5, 6}, // 键 30 单行成组
		6: {6, 8}, // NULL 对等组
		7: {6, 8},
	}
	for i, want := range cases {
		lo, hi := ResolveFrame(o, fs, i)
		if lo != want[0] || hi != want[1] {
			t.Errorf("i=%d RANGE CURRENT ROW = [%d,%d), 期望 [%d,%d)", i, lo, hi, want[0], want[1])
		}
	}
}

func TestRangeOffset(t *testing.T) {
	o := edgePartition()
	// RANGE BETWEEN 5 PRECEDING AND 5 FOLLOWING
	fs := FrameSpec{
		Mode:  Range,
		Start: Bound{Kind: OffsetPreceding, ValOffset: 5},
		End:   Bound{Kind: OffsetFollowing, ValOffset: 5},
	}
	cases := map[int][2]int{
		0: {0, 3}, // 当前键 10：[5,15] 只覆盖键 10 对等组
		3: {3, 5}, // 当前键 20：[15,25] 只覆盖键 20 对等组
		5: {5, 6}, // 当前键 30：[25,35] 只覆盖键 30
		6: {6, 8}, // NULL：只覆盖 NULL 对等组
	}
	for i, want := range cases {
		lo, hi := ResolveFrame(o, fs, i)
		if lo != want[0] || hi != want[1] {
			t.Errorf("i=%d RANGE 偏移帧 = [%d,%d), 期望 [%d,%d)", i, lo, hi, want[0], want[1])
		}
	}
}

func TestRangeUnbounded(t *testing.T) {
	o := edgePartition()
	fs := FrameSpec{
		Mode:  Range,
		Start: Bound{Kind: UnboundedPreceding},
		End:   Bound{Kind: CurrentRow},
	}
	lo, hi := ResolveFrame(o, fs, 4) // 键 20：分区起点到对等组尾
	if lo != 0 || hi != 5 {
		t.Errorf("UNBOUNDED PRECEDING..CURRENT ROW = [%d,%d), 期望 [0,5)", lo, hi)
	}
	lo, hi = ResolveFrame(o, fs, 7) // NULL 行：起点到 NULL 对等组尾（整个分区）
	if lo != 0 || hi != 8 {
		t.Errorf("NULL 行无界帧 = [%d,%d), 期望 [0,8)", lo, hi)
	}
}

func TestDescOrdering(t *testing.T) {
	rows := []Row{
		{ID: 1, OrderKey: fp(10)}, {ID: 2, OrderKey: fp(30)},
		{ID: 3, OrderKey: fp(20)}, {ID: 4, OrderKey: fp(20)},
	}
	o := sortPartition(rows, OrderSpec{Desc: true, Nulls: NullsLast})
	// 期望排序键：30,20,20,10
	wantKeys := []float64{30, 20, 20, 10}
	for i, k := range wantKeys {
		if *o.rows[i].OrderKey != k {
			t.Fatalf("DESC 排序位置 %d 键 = %v, 期望 %v", i, *o.rows[i].OrderKey, k)
		}
	}
	fs := FrameSpec{
		Mode:  Range,
		Start: Bound{Kind: OffsetPreceding, ValOffset: 5},
		End:   Bound{Kind: OffsetFollowing, ValOffset: 5},
	}
	// 当前键 20（i=1）：值范围 [15,25]，即两个键 20 的对等组
	lo, hi := ResolveFrame(o, fs, 1)
	if lo != 1 || hi != 3 {
		t.Errorf("DESC RANGE 偏移帧 = [%d,%d), 期望 [1,3)", lo, hi)
	}
}

func TestNullsFirst(t *testing.T) {
	rows := []Row{{ID: 1, OrderKey: nil}, {ID: 2, OrderKey: fp(1)}, {ID: 3, OrderKey: nil}}
	o := sortPartition(rows, OrderSpec{Nulls: NullsFirst})
	if o.rows[0].OrderKey != nil || o.rows[1].OrderKey != nil {
		t.Fatal("NULLS FIRST 未把 NULL 排到分区起点")
	}
	fs := FrameSpec{Mode: Range, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: CurrentRow}}
	lo, hi := ResolveFrame(o, fs, 0)
	if lo != 0 || hi != 2 {
		t.Errorf("NULLS FIRST 对等组 = [%d,%d), 期望 [0,2)", lo, hi)
	}
}

func TestFrameBeyondPartition(t *testing.T) {
	o := edgePartition()
	// ROWS BETWEEN 5 FOLLOWING AND 10 FOLLOWING：i=0 时整帧落在分区尾部，
	// 被夹到分区右界 [5,8)；这是标准的“帧大于分区”夹断行为，不是空帧。
	fs := FrameSpec{
		Mode:  Rows,
		Start: Bound{Kind: OffsetFollowing, RowOffset: 5},
		End:   Bound{Kind: OffsetFollowing, RowOffset: 10},
	}
	lo, hi := ResolveFrame(o, fs, 0)
	if lo != 5 || hi != 8 {
		t.Errorf("跨出右界的帧应夹到 [5,8)，得到 [%d,%d)", lo, hi)
	}
	// 真正的空帧：起点严格在终点之后（10 FOLLOWING .. 5 FOLLOWING 非法，
	// 改用 ROWS 1 PRECEDING 与排除当前行的构造），这里验证越界后不回扫
	fs2 := FrameSpec{
		Mode:  Rows,
		Start: Bound{Kind: OffsetFollowing, RowOffset: 8},
		End:   Bound{Kind: OffsetFollowing, RowOffset: 9},
	}
	lo, hi = ResolveFrame(o, fs2, 0)
	if lo != hi {
		t.Errorf("完全落在分区外的帧应为空，得到 [%d,%d)", lo, hi)
	}
}

func TestValidate(t *testing.T) {
	bad := []FrameSpec{
		{Mode: Rows, Start: Bound{Kind: UnboundedFollowing}, End: Bound{Kind: CurrentRow}},
		{Mode: Rows, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: UnboundedPreceding}},
		{Mode: Rows, Start: Bound{Kind: OffsetPreceding, RowOffset: 0}, End: Bound{Kind: CurrentRow}},
		{Mode: Range, Start: Bound{Kind: OffsetPreceding, ValOffset: -1}, End: Bound{Kind: CurrentRow}},
	}
	for i, fs := range bad {
		if err := fs.Validate(); err == nil {
			t.Errorf("非法帧 #%d 未被拒绝", i)
		}
	}
}
