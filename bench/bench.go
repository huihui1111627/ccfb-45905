package bench

import (
	"encoding/json"
	"math"
	"os"
	"runtime"
	"time"

	"windowop"
)

// CorrectnessCase 一组正确性对照结果。
type CorrectnessCase struct {
	Frame      string `json:"frame"`
	Order      string `json:"order"`
	Seed       int64  `json:"seed"`
	Rows       int    `json:"rows"`
	Partitions int    `json:"partitions"`
	Matched    bool   `json:"matched"`
	Mismatch   string `json:"mismatch,omitempty"`
}

// TimingPoint 性能曲线上的一个点。
type TimingPoint struct {
	N              int     `json:"n"`
	RefElapsedMS   float64 `json:"ref_elapsed_ms"`
	IncElapsedMS   float64 `json:"inc_elapsed_ms"`
	RefFrameOps    int64   `json:"ref_frame_ops"`
	IncFrameOps    int64   `json:"inc_frame_ops"`
	Speedup        float64 `json:"speedup"`
	IncPeakBytes   int64   `json:"inc_peak_bytes"`
	RefPeakAllocMB float64 `json:"ref_peak_alloc_mb"`
	IncPeakAllocMB float64 `json:"inc_peak_alloc_mb"`
}

// WindowPoint 固定分区大小、变化帧宽的点。
type WindowPoint struct {
	FrameRows    int     `json:"frame_rows"`
	RefMS        float64 `json:"ref_ms"`
	IncMS        float64 `json:"inc_ms"`
	Speedup      float64 `json:"speedup"`
	IncPeakBytes int64   `json:"inc_peak_bytes"`
}

// MemoryPoint 内存随分区大小的变化，精确 vs 预算降级。
type MemoryPoint struct {
	N                int64   `json:"n"`
	ExactPeakBytes   int64   `json:"exact_peak_bytes"`
	BoundedPeakBytes int64   `json:"bounded_peak_bytes"`
	BudgetBytes      int64   `json:"budget_bytes"`
	MedianRelErr     float64 `json:"median_rel_err"`
}

// Report 完整基准报告。
type Report struct {
	GeneratedAt string            `json:"generated_at"`
	GoVersion   string            `json:"go_version"`
	Correctness []CorrectnessCase `json:"correctness"`
	Timing      []TimingPoint     `json:"timing"`
	WindowSweep []WindowPoint     `json:"window_sweep"`
	Memory      []MemoryPoint     `json:"memory"`
}

func epsEqual(a, b windowop.NullFloat64) bool {
	if a.Valid != b.Valid {
		return false
	}
	if !a.Valid {
		return true
	}
	tol := 1e-9 * math.Max(1, math.Max(math.Abs(a.F), math.Abs(b.F)))
	return math.Abs(a.F-b.F) <= tol
}

// Verify 全量正确性矩阵：帧模板 × 排序定义 × 随机种子，全部聚合逐行对照。
func Verify() (cases []CorrectnessCase, allMatched bool) {
	allMatched = true
	seeds := []int64{1, 2, 3, 7, 42, 99, 1000, 31337}
	orders := []windowop.OrderSpec{
		{Dir: windowop.ASC, Nulls: windowop.NullsLast},
		{Dir: windowop.ASC, Nulls: windowop.NullsFirst},
		{Dir: windowop.DESC, Nulls: windowop.NullsLast},
		{Dir: windowop.DESC, Nulls: windowop.NullsFirst},
	}
	frames := frameTemplates()
	for _, seed := range seeds {
		rows := windowop.GenerateSmall(4, 150, 0.4, 0.08, 0.1, seed)
		for _, order := range orders {
			for _, frame := range frames {
				c := CorrectnessCase{
					Frame: frame.String(), Order: order.Dir.String() + "/" + order.Nulls.String(),
					Seed: seed, Rows: len(rows), Partitions: 4, Matched: true,
				}
				ref, _, err := windowop.RefEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
				if err != nil {
					c.Matched, c.Mismatch = false, err.Error()
				} else {
					inc, _, err := windowop.IncrementalEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
					if err != nil {
						c.Matched, c.Mismatch = false, err.Error()
					} else if msg := diffResults(ref, inc); msg != "" {
						c.Matched, c.Mismatch = false, msg
					}
				}
				if !c.Matched {
					allMatched = false
				}
				cases = append(cases, c)
			}
		}
	}
	return cases, allMatched
}

func diffResults(ref, inc []windowop.RowResult) string {
	if len(ref) != len(inc) {
		return "result length mismatch"
	}
	for i := range ref {
		if ref[i].FrameStart != inc[i].FrameStart || ref[i].FrameEnd != inc[i].FrameEnd {
			return "frame bounds differ at row " + itoa(ref[i].Row.ID)
		}
		for _, k := range windowop.AllAggKinds {
			if !epsEqual(ref[i].Aggs[k], inc[i].Aggs[k]) {
				return "agg " + string(k) + " differs at row " + itoa(ref[i].Row.ID)
			}
		}
	}
	return ""
}

func frameTemplates() []windowop.FrameSpec {
	off := func(k windowop.BoundKind, o float64) windowop.FrameBound {
		return windowop.FrameBound{Kind: k, Offset: o}
	}
	return []windowop.FrameSpec{
		{Type: windowop.RowsFrame, Start: off(windowop.UnboundedPreceding, 0), End: off(windowop.CurrentRow, 0)},
		{Type: windowop.RowsFrame, Start: off(windowop.CurrentRow, 0), End: off(windowop.UnboundedFollowing, 0)},
		{Type: windowop.RowsFrame, Start: off(windowop.UnboundedPreceding, 0), End: off(windowop.UnboundedFollowing, 0)},
		{Type: windowop.RowsFrame, Start: off(windowop.Preceding, 100), End: off(windowop.CurrentRow, 0)},
		{Type: windowop.RowsFrame, Start: off(windowop.Preceding, 100), End: off(windowop.Following, 50)},
		{Type: windowop.RowsFrame, Start: off(windowop.CurrentRow, 0), End: off(windowop.Following, 100)},
		{Type: windowop.RangeFrame, Start: off(windowop.UnboundedPreceding, 0), End: off(windowop.CurrentRow, 0)},
		{Type: windowop.RangeFrame, Start: off(windowop.Preceding, 500), End: off(windowop.CurrentRow, 0)},
		{Type: windowop.RangeFrame, Start: off(windowop.Preceding, 500), End: off(windowop.Following, 500)},
		{Type: windowop.RangeFrame, Start: off(windowop.CurrentRow, 0), End: off(windowop.Following, 500)},
		{Type: windowop.RangeFrame, Start: off(windowop.UnboundedPreceding, 0), End: off(windowop.UnboundedFollowing, 0)},
	}
}

func measureAllocMB(fn func()) float64 {
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	fn()
	runtime.ReadMemStats(&m2)
	return float64(m2.TotalAlloc-m1.TotalAlloc) / 1024 / 1024
}

// TimingSweep 单分区大小扫描，固定帧宽，验证复杂度曲线。
func TimingSweep() []TimingPoint {
	sizes := []int{2_000, 5_000, 10_000, 20_000, 40_000, 80_000, 160_000, 320_000}
	frame := windowop.FrameSpec{
		Type:  windowop.RowsFrame,
		Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: 1000},
		End:   windowop.FrameBound{Kind: windowop.Following, Offset: 1000},
	}
	order := windowop.OrderSpec{Dir: windowop.ASC, Nulls: windowop.NullsLast}
	out := make([]TimingPoint, 0, len(sizes))
	for _, n := range sizes {
		spec := windowop.GenSpec{
			SmallPartitions: 1, SmallMinRows: n, SmallMaxRows: n,
			TieRatio: 0.3, NullKeyRatio: 0.02, NullValueRatio: 0.05,
			DistinctMerchants: 100, TimeSpan: n / 2, Seed: int64(n),
		}
		rows := windowop.Generate(spec)
		var refRes, incRes []windowop.RowResult
		var refSt, incSt windowop.EngineStats
		refAlloc := measureAllocMB(func() {
			refRes, refSt, _ = windowop.RefEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
		})
		incAlloc := measureAllocMB(func() {
			incRes, incSt, _ = windowop.IncrementalEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
		})
		if msg := diffResults(refRes, incRes); msg != "" {
			panic("timing sweep correctness divergence: " + msg)
		}
		out = append(out, TimingPoint{
			N:            n,
			RefElapsedMS: float64(refSt.Elapsed) / 1e6,
			IncElapsedMS: float64(incSt.Elapsed) / 1e6,
			RefFrameOps:  refSt.FrameOps, IncFrameOps: incSt.FrameOps,
			Speedup:        float64(refSt.Elapsed) / float64(incSt.Elapsed),
			IncPeakBytes:   incSt.PeakBytes,
			RefPeakAllocMB: refAlloc, IncPeakAllocMB: incAlloc,
		})
	}
	return out
}

// WindowSweep 固定分区大小，帧宽从 10 扫到全分区，看参考实现随帧宽平方劣化、增量实现持平。
func WindowSweep(n int) []WindowPoint {
	order := windowop.OrderSpec{Dir: windowop.ASC, Nulls: windowop.NullsLast}
	spec := windowop.GenSpec{
		SmallPartitions: 1, SmallMinRows: n, SmallMaxRows: n,
		TieRatio: 0.3, NullKeyRatio: 0.02, NullValueRatio: 0.05,
		DistinctMerchants: 100, TimeSpan: n / 2, Seed: 424242,
	}
	rows := windowop.Generate(spec)
	widths := []int{10, 30, 100, 300, 1000, 3000, 10000, n / 4, n / 2}
	out := make([]WindowPoint, 0, len(widths))
	for _, w := range widths {
		frame := windowop.FrameSpec{
			Type:  windowop.RowsFrame,
			Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: float64(w)},
			End:   windowop.FrameBound{Kind: windowop.Following, Offset: float64(w)},
		}
		_, refSt, _ := windowop.RefEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
		_, incSt, _ := windowop.IncrementalEngine{}.Run(rows, frame, order, windowop.AllAggKinds, 0)
		out = append(out, WindowPoint{
			FrameRows: w,
			RefMS:     float64(refSt.Elapsed) / 1e6, IncMS: float64(incSt.Elapsed) / 1e6,
			Speedup:      float64(refSt.Elapsed) / float64(incSt.Elapsed),
			IncPeakBytes: incSt.PeakBytes,
		})
	}
	return out
}

// MemorySweep 精确模式 vs 预算降级模式的内存对比与中位数近似误差。
func MemorySweep() []MemoryPoint {
	order := windowop.OrderSpec{Dir: windowop.ASC, Nulls: windowop.NullsLast}
	sizes := []int{10_000, 40_000, 160_000}
	out := make([]MemoryPoint, 0, len(sizes))
	for _, n := range sizes {
		spec := windowop.GenSpec{
			SmallPartitions: 1, SmallMinRows: n, SmallMaxRows: n,
			TieRatio: 0.2, NullKeyRatio: 0.01, NullValueRatio: 0.03,
			DistinctMerchants: n / 20, TimeSpan: n, Seed: int64(n + 7),
		}
		rows := windowop.Generate(spec)
		frame := windowop.FrameSpec{
			Type:  windowop.RowsFrame,
			Start: windowop.FrameBound{Kind: windowop.Preceding, Offset: 2000},
			End:   windowop.FrameBound{Kind: windowop.Following, Offset: 2000},
		}
		ref, _, _ := windowop.RefEngine{}.Run(rows, frame, order,
			[]windowop.AggKind{windowop.AggMedian}, 0)
		// 精确模式峰值取增量引擎（参考实现无常驻状态，PeakBytes 恒为 0）。
		_, exactSt, _ := windowop.IncrementalEngine{}.Run(rows, frame, order,
			[]windowop.AggKind{windowop.AggMedian}, 0)
		// 预算设为分段树精确占用的 1/4，强制降级到有界摘要。
		budget := exactSt.PeakBytes / 4
		deg, degSt, _ := windowop.IncrementalEngine{}.Run(rows, frame, order,
			[]windowop.AggKind{windowop.AggMedian}, budget)
		var maxRel float64
		for i := range ref {
			a, b := ref[i].Aggs[windowop.AggMedian], deg[i].Aggs[windowop.AggMedian]
			if !a.Valid {
				continue
			}
			if r := math.Abs(a.F-b.F) / math.Max(1, math.Abs(a.F)); r > maxRel {
				maxRel = r
			}
		}
		out = append(out, MemoryPoint{
			N: int64(n), ExactPeakBytes: exactSt.PeakBytes,
			BoundedPeakBytes: degSt.PeakBytes, BudgetBytes: budget, MedianRelErr: maxRel,
		})
	}
	return out
}

// FullReport 跑全套并写出 JSON。
func FullReport(path string) error {
	r := Report{
		GeneratedAt: time.Now().Format(time.RFC3339),
		GoVersion:   runtime.Version(),
	}
	r.Correctness, _ = Verify()
	r.Timing = TimingSweep()
	r.WindowSweep = WindowSweep(40_000)
	r.Memory = MemorySweep()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// WriteReport 写出完整基准 JSON 报告。
func WriteReport(path string, r Report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// WriteCases 把正确性用例结果写成 JSON。
func WriteCases(path string, cases []CorrectnessCase) error {
	data, err := json.MarshalIndent(cases, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func itoa(i int64) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	p := len(buf)
	for i > 0 {
		p--
		buf[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		buf[p] = '-'
	}
	return string(buf[p:])
}
