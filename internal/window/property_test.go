package window

import "testing"

// TestFrameMonotonic 验证任何合法帧的 lo/hi 都随当前行单调不减——
// 这是滑动窗口增量算法（两个指针只向前走）成立的前提。
func TestFrameMonotonic(t *testing.T) {
	datasets := [][]Row{randomRows(11, 5, 80), edgeLikeRows()}
	specs := []OrderSpec{
		{Nulls: NullsLast}, {Desc: true, Nulls: NullsFirst},
		{Nulls: NullsFirst}, {Desc: true, Nulls: NullsLast},
	}
	for di, rows := range datasets {
		for _, spec := range specs {
			parts := groupPartitions(rows)
			for _, part := range parts {
				o := sortPartition(part, spec)
				for fi, fs := range testFrames() {
					prevLo, prevHi := -1, -1
					for i := range o.rows {
						lo, hi := ResolveFrame(o, fs, i)
						if lo < prevLo || hi < prevHi {
							t.Fatalf("数据集%d 分区%d 帧#%d 排序%v 边界非单调: i=%d [%d,%d) 上一帧 [%d,%d)",
								di, o.partID, fi, spec, i, lo, hi, prevLo, prevHi)
						}
						prevLo, prevHi = lo, hi
					}
				}
			}
		}
	}
}

// TestAllNullPartition 全 NULL 值分区：SUM/AVG/MIN/MAX/MEDIAN 必须返回 NULL，
// COUNT 为 0，COUNT(*) 为帧数。
func TestAllNullPartition(t *testing.T) {
	rows := []Row{
		{ID: 1, PartitionID: 1, OrderKey: fp(1), Value: nil},
		{ID: 2, PartitionID: 1, OrderKey: fp(2), Value: nil},
		{ID: 3, PartitionID: 1, OrderKey: fp(3), Value: nil},
	}
	fs := FrameSpec{Mode: Rows, Start: Bound{Kind: UnboundedPreceding}, End: Bound{Kind: CurrentRow}}
	ref := RunNaive(rows, fs, OrderSpec{}, AllAggKinds)
	got, _ := RunIncremental(rows, fs, OrderSpec{}, AllAggKinds)
	if ok, msg := ApproxEq(ref, got); !ok {
		t.Fatalf("全 NULL 分区增量结果不一致: %s", msg)
	}
	last := got.Rows[2].Vals
	for j, k := range AllAggKinds {
		switch k {
		case Count, CountRows, CountDistinct:
			if last[j] == nil {
				t.Errorf("%s 不应为 NULL", k)
			}
		default:
			if last[j] != nil {
				t.Errorf("%s 应为 NULL，实际 %v", k, *last[j])
			}
		}
	}
}
