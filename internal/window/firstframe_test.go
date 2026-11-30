package window

import "testing"

// TestFirstFrameNotStartingAtZero 锁定一个极易出错的场景：
// 帧定义为 k FOLLOWING 起算时，第一条帧的 lo 就大于 0。
// 增量/落盘实现若用“从空窗 [0,0) 逐格滑动”的写法，会把帧外行误计入状态。
func TestFirstFrameNotStartingAtZero(t *testing.T) {
	rows := randomRows(31337, 4, 200)
	frames := []FrameSpec{
		{Mode: Rows,
			Start: Bound{Kind: OffsetFollowing, RowOffset: 5},
			End:   Bound{Kind: OffsetFollowing, RowOffset: 10}},
		{Mode: Rows,
			Start: Bound{Kind: OffsetFollowing, RowOffset: 1},
			End:   Bound{Kind: UnboundedFollowing}},
		{Mode: Range,
			Start: Bound{Kind: OffsetFollowing, ValOffset: 3},
			End:   Bound{Kind: UnboundedFollowing}},
	}
	cfgs := []SpillConfig{
		{MaxStateBytes: 1 << 30, BlockRows: 64, MaxCachedBlocks: 4, DistinctCap: 64}, // 纯内存
		{MaxStateBytes: 1, BlockRows: 13, MaxCachedBlocks: 3, DistinctCap: 64},       // 强制落盘
	}
	for fi, fs := range frames {
		ref := RunNaive(rows, fs, OrderSpec{Nulls: NullsLast}, AllAggKinds)
		inc, _ := RunIncremental(rows, fs, OrderSpec{Nulls: NullsLast}, AllAggKinds)
		if ok, msg := ApproxEq(ref, inc); !ok {
			t.Fatalf("帧#%d 增量实现不一致: %s", fi, msg)
		}
		for ci, cfg := range cfgs {
			got, _, err := RunSpill(rows, fs, OrderSpec{Nulls: NullsLast}, AllAggKinds, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if ok, msg := ApproxEq(ref, got); !ok {
				t.Fatalf("帧#%d 落盘配置#%d 不一致: %s", fi, ci, msg)
			}
		}
	}
}
