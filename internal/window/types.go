// Package window 实现窗口函数执行算子：
// ROWS / RANGE 两种帧模式、可减与不可减聚合的增量执行、
// 逐行重算参考实现，以及分区超出内存预算时的落盘外部实现。
package window

import (
	"errors"
	"fmt"
)

// Row 是输入的一行。OrderKey / Value 用 nil 表示 SQL NULL。
type Row struct {
	ID          int64
	PartitionID int64
	OrderKey    *float64 // 排序键（交易时间）
	Value       *float64 // 被聚合的值（交易金额），nil = NULL
	DistinctKey int64    // 去重键（商户号）
}

// FrameMode 帧模式。
type FrameMode int

const (
	Rows  FrameMode = iota // 按物理行数
	Range                  // 按排序值范围
)

func (m FrameMode) String() string {
	if m == Rows {
		return "ROWS"
	}
	return "RANGE"
}

// BoundKind 帧边界种类。
type BoundKind int

const (
	UnboundedPreceding BoundKind = iota
	OffsetPreceding
	CurrentRow
	OffsetFollowing
	UnboundedFollowing
)

// Bound 是一条帧边界。ROWS 用 RowOffset，RANGE 用 ValOffset。
type Bound struct {
	Kind      BoundKind
	RowOffset int     // ROWS：偏移行数，>= 1
	ValOffset float64 // RANGE：偏移值，>= 0（0 等价于 CURRENT ROW 的对等组）
}

// FrameSpec 帧定义（BETWEEN <start> AND <end>）。
type FrameSpec struct {
	Mode       FrameMode
	Start, End Bound
}

// NullOrdering NULL 排序位置。
type NullOrdering int

const (
	NullsFirst NullOrdering = iota
	NullsLast
)

func (n NullOrdering) String() string {
	if n == NullsFirst {
		return "NULLS FIRST"
	}
	return "NULLS LAST"
}

// OrderSpec 排序规格。
type OrderSpec struct {
	Desc  bool
	Nulls NullOrdering
}

// AggKind 聚合函数种类。
type AggKind int

const (
	Sum       AggKind = iota
	Count             // COUNT(value)：非 NULL 行数，空帧返回 0
	CountRows         // COUNT(*)：帧内全部行数，空帧返回 0
	Avg
	Min
	Max
	Median // PERCENTILE_CONT(0.5)：偶数个取中间两个的平均
	CountDistinct
)

func (a AggKind) String() string {
	switch a {
	case Sum:
		return "SUM"
	case Count:
		return "COUNT"
	case CountRows:
		return "COUNT_ROWS"
	case Avg:
		return "AVG"
	case Min:
		return "MIN"
	case Max:
		return "MAX"
	case Median:
		return "MEDIAN"
	case CountDistinct:
		return "COUNT_DISTINCT"
	}
	return "UNKNOWN"
}

// AllAggKinds 全部聚合函数。
var AllAggKinds = []AggKind{Sum, Count, CountRows, Avg, Min, Max, Median, CountDistinct}

// ResultRow 是一行的输出，Vals 与请求的聚合列表一一对应。
type ResultRow struct {
	RowID int64      `json:"rowId"`
	Vals  []*float64 `json:"vals"`
}

// Output 是一次执行的全部输出，按输入顺序排列。
type Output struct {
	Kinds []AggKind   `json:"-"`
	Rows  []ResultRow `json:"rows"`
}

// RunStats 执行统计，用于耗时 / 内存曲线。
type RunStats struct {
	Mode         string // naive / incremental / spill
	Partitions   int
	Rows         int
	TreeNodes    int   // 值域计数线段树叶子容量
	DistinctKeys int   // 去重键基数峰值
	StateBytes   int64 // 算子自身状态的估算占用（不含输入与输出）
	SpillBlocks  int   // 落盘块数
	SpillBytes   int64 // 落盘临时文件字节
	SpilledParts int   // 走落盘路径的分区数
}

// Validate 校验帧定义是否合法。
func (fs FrameSpec) Validate() error {
	if fs.Start.Kind == UnboundedFollowing {
		return errors.New("帧起点不能是 UNBOUNDED FOLLOWING")
	}
	if fs.End.Kind == UnboundedPreceding {
		return errors.New("帧终点不能是 UNBOUNDED PRECEDING")
	}
	for _, b := range []Bound{fs.Start, fs.End} {
		switch fs.Mode {
		case Rows:
			if (b.Kind == OffsetPreceding || b.Kind == OffsetFollowing) && b.RowOffset < 1 {
				return fmt.Errorf("ROWS 偏移必须 >= 1，得到 %d", b.RowOffset)
			}
			if b.Kind == CurrentRow && b.RowOffset != 0 {
				return errors.New("CURRENT ROW 不能带行数偏移")
			}
		case Range:
			if (b.Kind == OffsetPreceding || b.Kind == OffsetFollowing) && b.ValOffset < 0 {
				return fmt.Errorf("RANGE 偏移不能为负，得到 %v", b.ValOffset)
			}
			if b.Kind == CurrentRow && b.ValOffset != 0 {
				return errors.New("CURRENT ROW 不能带值偏移")
			}
			if mathIsInf(b.ValOffset) {
				return errors.New("RANGE 偏移不能是无穷大")
			}
		default:
			return fmt.Errorf("未知帧模式 %d", fs.Mode)
		}
	}
	return nil
}

func mathIsInf(f float64) bool {
	return f != f || f > 1e308 || f < -1e308
}
