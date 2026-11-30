package window

import (
	"math/rand"
	"testing"
)

// 测试用帧定义：覆盖 ROWS/RANGE、有界/无界、CURRENT ROW、偏移、空帧。
func testFrames() []FrameSpec {
	return []FrameSpec{
		{Mode: Rows, Start: Bound{Kind: UnboundedPreceding}, End: Bound{Kind: CurrentRow}},
		{Mode: Rows, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: UnboundedFollowing}},
		{Mode: Rows, Start: Bound{Kind: UnboundedPreceding}, End: Bound{Kind: UnboundedFollowing}},
		{Mode: Rows, Start: Bound{Kind: OffsetPreceding, RowOffset: 3}, End: Bound{Kind: CurrentRow}},
		{Mode: Rows, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: OffsetFollowing, RowOffset: 3}},
		{Mode: Rows, Start: Bound{Kind: OffsetPreceding, RowOffset: 5}, End: Bound{Kind: OffsetFollowing, RowOffset: 2}},
		{Mode: Rows, Start: Bound{Kind: OffsetPreceding, RowOffset: 100}, End: Bound{Kind: OffsetFollowing, RowOffset: 100}}, // 窗口比分区大
		{Mode: Rows, Start: Bound{Kind: OffsetFollowing, RowOffset: 5}, End: Bound{Kind: OffsetFollowing, RowOffset: 10}},    // 空帧
		{Mode: Range, Start: Bound{Kind: UnboundedPreceding}, End: Bound{Kind: CurrentRow}},
		{Mode: Range, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: UnboundedFollowing}},
		{Mode: Range, Start: Bound{Kind: UnboundedPreceding}, End: Bound{Kind: UnboundedFollowing}},
		{Mode: Range, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: CurrentRow}},
		{Mode: Range, Start: Bound{Kind: OffsetPreceding, ValOffset: 7}, End: Bound{Kind: CurrentRow}},
		{Mode: Range, Start: Bound{Kind: CurrentRow}, End: Bound{Kind: OffsetFollowing, ValOffset: 7}},
		{Mode: Range, Start: Bound{Kind: OffsetPreceding, ValOffset: 13}, End: Bound{Kind: OffsetFollowing, ValOffset: 4}},
		{Mode: Range, Start: Bound{Kind: OffsetPreceding, ValOffset: 1e6}, End: Bound{Kind: OffsetFollowing, ValOffset: 1e6}}, // 窗口比分区大
	}
}

func randomRows(seed int64, parts, perPart int) []Row {
	rng := rand.New(rand.NewSource(seed))
	var rows []Row
	var id int64 = 1
	for p := 0; p < parts; p++ {
		// 小值域制造大量对等键，部分键/值为 NULL
		for i := 0; i < perPart; i++ {
			r := Row{ID: id, PartitionID: int64(p + 1), DistinctKey: int64(rng.Intn(8)) + 1}
			id++
			if rng.Float64() < 0.1 {
				r.OrderKey = nil
			} else {
				k := float64(rng.Intn(12))
				r.OrderKey = &k
			}
			if rng.Float64() < 0.15 {
				r.Value = nil
			} else {
				v := float64(rng.Intn(20) + 1)
				r.Value = &v
			}
			rows = append(rows, r)
		}
	}
	return rows
}

func TestIncrementalMatchesNaive(t *testing.T) {
	datasets := [][]Row{
		randomRows(1, 4, 120),
		randomRows(2, 1, 60),
		randomRows(3, 8, 40),
		edgeLikeRows(),
	}
	orderSpecs := []OrderSpec{
		{Desc: false, Nulls: NullsLast},
		{Desc: true, Nulls: NullsLast},
		{Desc: false, Nulls: NullsFirst},
		{Desc: true, Nulls: NullsFirst},
	}
	for di, rows := range datasets {
		for _, spec := range orderSpecs {
			for fi, fs := range testFrames() {
				ref := RunNaive(rows, fs, spec, AllAggKinds)
				got, _ := RunIncremental(rows, fs, spec, AllAggKinds)
				if ok, msg := ApproxEq(ref, got); !ok {
					t.Fatalf("数据集%d 帧#%d(%s) 排序%v/%v 增量结果与参考实现不一致: %s",
						di, fi, fs.Mode, spec.Desc, spec.Nulls, msg)
				}
			}
		}
	}
}

func TestSpillMatchesNaive(t *testing.T) {
	rows := randomRows(99, 3, 300)
	// 块缓存保持极小以强制频繁读盘；去重表容量按测试数据商户基数（8）给足，
	// 满足“帧内不同键数 <= 容量”的精确去重前提
	cfg := SpillConfig{MaxStateBytes: 1, BlockRows: 37, MaxCachedBlocks: 4, DistinctCap: 32}
	for fi, fs := range testFrames() {
		for _, spec := range []OrderSpec{
			{Nulls: NullsLast},
			{Desc: true, Nulls: NullsFirst},
		} {
			ref := RunNaive(rows, fs, spec, AllAggKinds)
			got, stats, err := RunSpill(rows, fs, spec, AllAggKinds, cfg)
			if err != nil {
				t.Fatalf("落盘执行出错: %v", err)
			}
			if stats.SpilledParts == 0 {
				t.Fatalf("帧#%d 期望触发落盘但没有", fi)
			}
			if ok, msg := ApproxEq(ref, got); !ok {
				t.Fatalf("帧#%d(%s) 排序%v 落盘结果与参考实现不一致: %s",
					fi, fs.Mode, spec.Nulls, msg)
			}
		}
	}
}

func TestSpillBudgetRouting(t *testing.T) {
	rows := randomRows(7, 2, 500)
	fs := FrameSpec{Mode: Rows, Start: Bound{Kind: OffsetPreceding, RowOffset: 10}, End: Bound{Kind: CurrentRow}}
	// 预算极大：不应落盘
	big, stats, err := RunSpill(rows, fs, OrderSpec{}, AllAggKinds,
		SpillConfig{MaxStateBytes: 1 << 30, BlockRows: 64, MaxCachedBlocks: 4})
	if err != nil {
		t.Fatal(err)
	}
	if stats.SpilledParts != 0 {
		t.Fatalf("大预算不应落盘，实际落盘 %d 个分区", stats.SpilledParts)
	}
	ref := RunNaive(rows, fs, OrderSpec{}, AllAggKinds)
	if ok, msg := ApproxEq(ref, big); !ok {
		t.Fatalf("内存路径结果不一致: %s", msg)
	}
}

// edgeLikeRows 覆盖：单元素、全 NULL 值、全对等键、全 NULL 键。
func edgeLikeRows() []Row {
	f := func(v float64) *float64 { return &v }
	rows := []Row{
		{ID: 1, PartitionID: 1, OrderKey: f(5), Value: f(1), DistinctKey: 1},
		{ID: 2, PartitionID: 2, OrderKey: f(5), Value: nil, DistinctKey: 1},
		{ID: 3, PartitionID: 2, OrderKey: f(5), Value: nil, DistinctKey: 1},
		{ID: 4, PartitionID: 3, OrderKey: f(9), Value: f(2), DistinctKey: 1},
		{ID: 5, PartitionID: 3, OrderKey: f(9), Value: f(2), DistinctKey: 1},
		{ID: 6, PartitionID: 3, OrderKey: f(9), Value: f(2), DistinctKey: 1},
		{ID: 7, PartitionID: 4, OrderKey: nil, Value: f(3), DistinctKey: 1},
		{ID: 8, PartitionID: 4, OrderKey: nil, Value: f(4), DistinctKey: 2},
	}
	return rows
}

func TestCountTree(t *testing.T) {
	tree := NewCountTree([]float64{3, 1, 2, 1, 3, 3})
	for _, v := range []float64{3, 1, 2, 1, 3, 3} {
		tree.Add(v)
	}
	if tree.Total() != 6 {
		t.Fatalf("Total=%d 期望 6", tree.Total())
	}
	if m := tree.Min(); m == nil || *m != 1 {
		t.Fatalf("Min=%v 期望 1", m)
	}
	if m := tree.Max(); m == nil || *m != 3 {
		t.Fatalf("Max=%v 期望 3", m)
	}
	if m := tree.Median(); m == nil || *m != 2.5 {
		t.Fatalf("Median=%v 期望 2.5", m)
	}
	tree.Remove(1)
	tree.Remove(1)
	if m := tree.Median(); m == nil || *m != 3 {
		t.Fatalf("删除后 Median=%v 期望 3", m)
	}
	empty := NewCountTree(nil)
	if empty.Min() != nil || empty.Median() != nil {
		t.Fatal("空树应返回 nil")
	}
}
