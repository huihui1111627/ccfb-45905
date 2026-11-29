package windowop

import "fmt"

// 核心类型定义。
//
// 语义对齐 SQL 标准的窗口函数（OVER 子句）：
//   - 帧类型支持 ROWS（按物理行数）与 RANGE（按排序值范围）
//   - 排序支持 ASC/DESC、NULLS FIRST/LAST
//   - 同一排序键的行互为 peer（同值行），RANGE 帧按 peer 组整体进出
//   - 聚合输入的度量值为 NULL 时，按标准聚合语义跳过（COUNT 不计、SUM/AVG/MAX/MIN/MEDIAN 忽略）

// Direction 排序方向。
type Direction int

const (
	ASC Direction = iota
	DESC
)

func (d Direction) String() string {
	if d == DESC {
		return "DESC"
	}
	return "ASC"
}

// NullOrder 空值排序位置。
type NullOrder int

const (
	NullsFirst NullOrder = iota
	NullsLast
)

func (n NullOrder) String() string {
	if n == NullsFirst {
		return "NULLS FIRST"
	}
	return "NULLS LAST"
}

// OrderSpec 窗口 ORDER BY 的定义（单列）。
type OrderSpec struct {
	Dir   Direction
	Nulls NullOrder
}

// NullFloat64 可空浮点。Valid=false 表示 SQL NULL。
type NullFloat64 struct {
	F     float64
	Valid bool
}

// Row 一行输入。
//
//	Partition  分区键（PARTITION BY）
//	OrderKey   ORDER BY 的值，KeyNull=true 时为 SQL NULL
//	Value      聚合度量值，Valid=false 表示 NULL
//	Merchant   去重计数对象（如商户号），-1 表示 NULL
//	ID         行的唯一标识
type Row struct {
	ID        int64
	Partition int
	OrderKey  float64
	KeyNull   bool
	Value     NullFloat64
	Merchant  int64
}

// FrameType 帧类型。
type FrameType int

const (
	RowsFrame FrameType = iota
	RangeFrame
)

func (t FrameType) String() string {
	if t == RangeFrame {
		return "RANGE"
	}
	return "ROWS"
}

// String 帧的可读描述，如 ROWS BETWEEN 100 PRECEDING AND 50 FOLLOWING。
func (f FrameSpec) String() string {
	return f.Type.String() + " " + f.Start.String() + " .. " + f.End.String()
}

// BoundKind 帧边界种类。
type BoundKind int

const (
	UnboundedPreceding BoundKind = iota
	Preceding
	CurrentRow
	Following
	UnboundedFollowing
)

func (k BoundKind) String() string {
	switch k {
	case UnboundedPreceding:
		return "UNBOUNDED PRECEDING"
	case Preceding:
		return "PRECEDING"
	case CurrentRow:
		return "CURRENT ROW"
	case Following:
		return "FOLLOWING"
	case UnboundedFollowing:
		return "UNBOUNDED FOLLOWING"
	}
	return "?"
}

// FrameBound 帧边界。Offset 仅对 Preceding/Following 有效：
// ROWS 下为行数（必须为非负整数），RANGE 下为排序值的差值（非负浮点）。
type FrameBound struct {
	Kind   BoundKind
	Offset float64
}

// String 带偏移量的边界描述。
func (b FrameBound) String() string {
	switch b.Kind {
	case Preceding:
		return trimOffset(b.Offset) + " PRECEDING"
	case Following:
		return trimOffset(b.Offset) + " FOLLOWING"
	default:
		return b.Kind.String()
	}
}

func trimOffset(o float64) string {
	if o == float64(int64(o)) {
		return fmt.Sprintf("%d", int64(o))
	}
	return fmt.Sprintf("%g", o)
}

// FrameSpec 窗口帧定义。
type FrameSpec struct {
	Type  FrameType
	Start FrameBound
	End   FrameBound
}

// AggKind 聚合函数标识。
type AggKind string

const (
	AggSum           AggKind = "sum"            // 可增量加减
	AggCount         AggKind = "count"          // 可增量加减（COUNT(度量列)，忽略 NULL）
	AggAvg           AggKind = "avg"            // 可增量加减
	AggMax           AggKind = "max"            // 不可减：分段树 / 单调队列
	AggMin           AggKind = "min"            // 不可减：分段树 / 单调队列
	AggMedian        AggKind = "median"         // 不可减：分段树（精确）/ 有界内存摘要（近似）
	AggCountDistinct AggKind = "count_distinct" // 频次表增量维护
)

// AllAggKinds 全部聚合函数。
var AllAggKinds = []AggKind{AggSum, AggCount, AggAvg, AggMax, AggMin, AggMedian, AggCountDistinct}

// Subtractable 可增量加减的聚合（离开帧的行可以直接减掉）。
func Subtractable(k AggKind) bool {
	switch k {
	case AggSum, AggCount, AggAvg, AggCountDistinct:
		return true
	}
	return false
}

// RowResult 一行的窗口输出。FrameStart/FrameEnd 为排序后位置（含端点）；
// 空帧时二者为 (-1,-1)。
type RowResult struct {
	Row        Row
	FrameStart int
	FrameEnd   int
	Aggs       map[AggKind]NullFloat64
}

// EngineStats 一次执行的统计信息。
type EngineStats struct {
	// PeakBytes 算子自身数据结构的估算峰值内存（不含输入切片）。
	PeakBytes int64
	// Mode exact / bounded-memory 等模式说明。
	Mode string
	// ApproxAggs 降级为近似计算的聚合列表。
	ApproxAggs []AggKind
	// FrameOps 增量引擎：add/remove 总次数；参考引擎：帧内扫描总行数。
	FrameOps int64
	Elapsed  int64 // 纳秒
}

// Engine 窗口算子接口。
type Engine interface {
	Name() string
	Run(rows []Row, frame FrameSpec, order OrderSpec, aggs []AggKind, memBudget int64) ([]RowResult, EngineStats, error)
}
