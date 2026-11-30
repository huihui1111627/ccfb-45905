package window

// 本文件只放供外部包（bench 轨迹生成）使用的导出包装，
// 核心语义仍在 frame.go / naive.go 的未导出实现里。

// GroupForTrace 按分区号分组（保持输入相对顺序）。
func GroupForTrace(rows []Row) [][]Row { return groupPartitions(rows) }

// SortForTrace 按排序规格返回一个分区排序后的行切片。
func SortForTrace(part []Row, spec OrderSpec) []Row {
	return sortPartition(part, spec).rows
}

// NewOrderedForTrace 用已排序行构造有序分区视图。
func NewOrderedForTrace(sorted []Row, spec OrderSpec) ordered {
	o := sortPartition(sorted, spec)
	return o
}

// PeerRangeForTrace 返回第 i 行对等组的 [lo, hi)；NULL 键返回 NULL 对等组。
func PeerRangeForTrace(o ordered, i int) (int, int) {
	if o.rows[i].OrderKey == nil {
		return o.nullPeerRange(i)
	}
	nnLo, nnHi := o.nonNullRange()
	return o.peerRange(i, nnLo, nnHi)
}

// EdgeDatasetForTrace 构造动画用的小数据集：
// 同时间戳爆发、NULL 键、NULL 值、不同商户号。
func EdgeDatasetForTrace() []Row {
	fp := func(v float64) *float64 { return &v }
	return []Row{
		{ID: 1, PartitionID: 1, OrderKey: fp(10), Value: fp(100), DistinctKey: 1},
		{ID: 2, PartitionID: 1, OrderKey: fp(10), Value: fp(200), DistinctKey: 2},
		{ID: 3, PartitionID: 1, OrderKey: fp(10), Value: nil, DistinctKey: 3},
		{ID: 4, PartitionID: 1, OrderKey: fp(20), Value: fp(400), DistinctKey: 1},
		{ID: 5, PartitionID: 1, OrderKey: fp(20), Value: fp(500), DistinctKey: 4},
		{ID: 6, PartitionID: 1, OrderKey: fp(30), Value: fp(50), DistinctKey: 2},
		{ID: 7, PartitionID: 1, OrderKey: fp(30), Value: fp(600), DistinctKey: 5},
		{ID: 8, PartitionID: 1, OrderKey: fp(40), Value: fp(80), DistinctKey: 2},
		{ID: 9, PartitionID: 1, OrderKey: nil, Value: fp(700), DistinctKey: 5},
		{ID: 10, PartitionID: 1, OrderKey: nil, Value: fp(900), DistinctKey: 6},
		{ID: 11, PartitionID: 1, OrderKey: fp(55), Value: fp(300), DistinctKey: 1},
		{ID: 12, PartitionID: 1, OrderKey: fp(55), Value: fp(350), DistinctKey: 7},
	}
}
