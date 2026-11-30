// Package bench 负责端到端基准：差分校验、耗时/内存曲线、落盘验证、动画轨迹。
package bench

import (
	"runtime"
	"time"

	"windowbench/internal/data"
	"windowbench/internal/window"
)

// CorrectnessReport 是一次全矩阵差分校验的结果。
type CorrectnessReport struct {
	Cases        int     `json:"cases"`
	Passed       int     `json:"passed"`
	Failed       int     `json:"failed"`
	FirstFailure string  `json:"firstFailure,omitempty"`
	DurationMS   float64 `json:"durationMs"`
}

// FrameCase 描述一个被校验的帧。
type FrameCase struct {
	Name  string           `json:"name"`
	Frame window.FrameSpec `json:"frame"`
	Order window.OrderSpec `json:"order"`
}

// StandardFrames 返回基准/校验共用的帧定义集合。
func StandardFrames() []FrameCase {
	rowsOffset := func(kind window.BoundKind, n int) window.Bound {
		return window.Bound{Kind: kind, RowOffset: n}
	}
	valOffset := func(kind window.BoundKind, v float64) window.Bound {
		return window.Bound{Kind: kind, ValOffset: v}
	}
	cur := window.Bound{Kind: window.CurrentRow}
	up := window.Bound{Kind: window.UnboundedPreceding}
	uf := window.Bound{Kind: window.UnboundedFollowing}
	return []FrameCase{
		{"ROWS 累计(无界起点..当前行)", window.FrameSpec{Mode: window.Rows, Start: up, End: cur}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 当前行..无界终点", window.FrameSpec{Mode: window.Rows, Start: cur, End: uf}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 全分区", window.FrameSpec{Mode: window.Rows, Start: up, End: uf}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 100 前..当前行", window.FrameSpec{Mode: window.Rows, Start: rowsOffset(window.OffsetPreceding, 100), End: cur}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 当前行..100 后", window.FrameSpec{Mode: window.Rows, Start: cur, End: rowsOffset(window.OffsetFollowing, 100)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 1万 前..1万 后(用户场景)", window.FrameSpec{Mode: window.Rows, Start: rowsOffset(window.OffsetPreceding, 10000), End: rowsOffset(window.OffsetFollowing, 10000)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 5 前..2 后", window.FrameSpec{Mode: window.Rows, Start: rowsOffset(window.OffsetPreceding, 5), End: rowsOffset(window.OffsetFollowing, 2)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"ROWS 窗口大于分区", window.FrameSpec{Mode: window.Rows, Start: rowsOffset(window.OffsetPreceding, 100000), End: rowsOffset(window.OffsetFollowing, 100000)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 累计(无界起点..对等组)", window.FrameSpec{Mode: window.Range, Start: up, End: cur}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 对等组..无界终点", window.FrameSpec{Mode: window.Range, Start: cur, End: uf}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 全分区", window.FrameSpec{Mode: window.Range, Start: up, End: uf}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 仅对等组", window.FrameSpec{Mode: window.Range, Start: cur, End: cur}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 100 前..当前对等组", window.FrameSpec{Mode: window.Range, Start: valOffset(window.OffsetPreceding, 100), End: cur}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 对等组..100 后", window.FrameSpec{Mode: window.Range, Start: cur, End: valOffset(window.OffsetFollowing, 100)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE 500 前..500 后", window.FrameSpec{Mode: window.Range, Start: valOffset(window.OffsetPreceding, 500), End: valOffset(window.OffsetFollowing, 500)}, window.OrderSpec{Nulls: window.NullsLast}},
		{"RANGE DESC 500 前..500 后", window.FrameSpec{Mode: window.Range, Start: valOffset(window.OffsetPreceding, 500), End: valOffset(window.OffsetFollowing, 500)}, window.OrderSpec{Desc: true, Nulls: window.NullsFirst}},
		{"RANGE NULLS FIRST 累计", window.FrameSpec{Mode: window.Range, Start: up, End: cur}, window.OrderSpec{Nulls: window.NullsFirst}},
	}
}

// Correctness 对全部帧 × 全部聚合跑三套实现的差分校验。
// naive 逐行重算为标准答案；incremental 与 spill 必须逐行一致。
// 用命名返回值，defer 才能在 return 求值后写入总耗时。
func Correctness(rows []window.Row, spillCfg window.SpillConfig) (rep CorrectnessReport) {
	start := time.Now()
	defer func() { rep.DurationMS = float64(time.Since(start).Microseconds()) / 1000.0 }()

	for _, fc := range StandardFrames() {
		rep.Cases++
		ref := window.RunNaive(rows, fc.Frame, fc.Order, window.AllAggKinds)
		got, _ := window.RunIncremental(rows, fc.Frame, fc.Order, window.AllAggKinds)
		if ok, msg := window.ApproxEq(ref, got); !ok {
			rep.Failed++
			if rep.FirstFailure == "" {
				rep.FirstFailure = fc.Name + " [incremental] " + msg
			}
			continue
		}
		spilled, _, err := window.RunSpill(rows, fc.Frame, fc.Order, window.AllAggKinds, spillCfg)
		if err != nil {
			rep.Failed++
			if rep.FirstFailure == "" {
				rep.FirstFailure = fc.Name + " [spill] " + err.Error()
			}
			continue
		}
		if ok, msg := window.ApproxEq(ref, spilled); !ok {
			rep.Failed++
			if rep.FirstFailure == "" {
				rep.FirstFailure = fc.Name + " [spill] " + msg
			}
			continue
		}
		rep.Passed++
	}
	return rep
}

// Point 是曲线上的一个测量点。
type Point struct {
	Label         string  `json:"label"`
	Size          int     `json:"size"`
	Window        int     `json:"window"`
	NaiveMS       float64 `json:"naiveMs,omitempty"`
	IncrementMS   float64 `json:"incrementMs"`
	SpillMS       float64 `json:"spillMs,omitempty"`
	Speedup       float64 `json:"speedup,omitempty"`
	StateBytes    int64   `json:"stateBytes"`
	TreeNodes     int     `json:"treeNodes"`
	SpillBytes    int64   `json:"spillBytes,omitempty"`
	SpilledParts  int     `json:"spilledParts,omitempty"`
	HeapAllocPeak int64   `json:"heapAllocPeak"`
}

// Series 是一条曲线（固定其他维度，扫一个维度）。
type Series struct {
	Name   string  `json:"name"`
	XAxis  string  `json:"xAxis"`
	Points []Point `json:"points"`
}

func timedRun(f func()) float64 {
	runtime.GC()
	start := time.Now()
	f()
	return float64(time.Since(start).Microseconds()) / 1000.0
}

// heapPeak 测量一次运行期间的堆增量峰值。
// runtime.ReadMemStats 会触发 STW，不能紧轮询；这里用 2ms 节拍低频采样，
// 把对被测函数的干扰控制在可接受范围。
func heapPeak(f func()) int64 {
	var peak, base uint64
	var m0 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	base = m0.HeapAlloc
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				close(done)
				return
			case <-ticker.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak {
					peak = m.HeapAlloc
				}
			}
		}
	}()
	f()
	// 函数返回前再同步采一次：快于采样节拍的短任务也能拿到非零峰值
	var mEnd runtime.MemStats
	runtime.ReadMemStats(&mEnd)
	if mEnd.HeapAlloc > peak {
		peak = mEnd.HeapAlloc
	}
	close(stop)
	<-done
	if peak < base {
		return 0
	}
	return int64(peak - base)
}

// WindowSweep 固定数据规模，扫描窗口宽度。
// includeNaive=false 时只跑增量/落盘（用于 naive 无法承受的大数据集）。
// measureHeap 控制是否做堆峰值采样（每条曲线只在一处测量，避免重复 STW）。
func WindowSweep(spec data.Spec, mode window.FrameMode, widths []int, includeNaive, measureHeap bool, spillCfg window.SpillConfig, kinds []window.AggKind) Series {
	rows := data.Generate(spec)
	out := Series{Name: "窗口宽度扫描 (" + mode.String() + ")", XAxis: "窗口宽度（行/值）"}
	for _, w := range widths {
		fs := frameOf(mode, w)
		p := Point{Label: itoa(w), Window: w, Size: len(rows)}
		if includeNaive {
			p.NaiveMS = timedRun(func() {
				window.RunNaive(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
			})
		}
		var stats window.RunStats
		p.IncrementMS = timedRun(func() {
			_, stats = window.RunIncremental(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
		})
		p.StateBytes, p.TreeNodes = stats.StateBytes, stats.TreeNodes
		if spillCfg.MaxStateBytes > 0 {
			var s2 window.RunStats
			p.SpillMS = timedRun(func() {
				_, s2, _ = window.RunSpill(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds, spillCfg)
			})
			p.SpillBytes, p.SpilledParts = s2.SpillBytes, s2.SpilledParts
		}
		if p.NaiveMS > 0 {
			p.Speedup = p.NaiveMS / p.IncrementMS
		}
		if measureHeap {
			p.HeapAllocPeak = heapPeak(func() {
				window.RunIncremental(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
			})
		}
		out.Points = append(out.Points, p)
	}
	return out
}

// PartitionSweep 固定窗口宽度，扫描单分区行数。
// naiveLimit 以内的点跑参考实现，更大的点只跑增量，避免平方级成本失控。
func PartitionSweep(sizes []int, windowWidth, naiveLimit int, kinds []window.AggKind) Series {
	fs := window.FrameSpec{
		Mode:  window.Rows,
		Start: window.Bound{Kind: window.OffsetPreceding, RowOffset: windowWidth},
		End:   window.Bound{Kind: window.OffsetFollowing, RowOffset: windowWidth},
	}
	out := Series{Name: "分区大小扫描 (ROWS 帧宽 " + itoa(windowWidth) + ")", XAxis: "单分区行数"}
	for _, n := range sizes {
		spec := data.Spec{SmallParts: 1, SmallPerPart: n, TieRatio: 0.3,
			NullKeyRatio: 0.02, NullValRatio: 0.05, Merchants: n/4 + 8, Seed: 4242}
		rows := data.Generate(spec)
		p := Point{Label: itoa(n), Size: n, Window: windowWidth}
		if n <= naiveLimit {
			p.NaiveMS = timedRun(func() {
				window.RunNaive(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
			})
		}
		var stats window.RunStats
		p.IncrementMS = timedRun(func() {
			_, stats = window.RunIncremental(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
		})
		p.StateBytes, p.TreeNodes = stats.StateBytes, stats.TreeNodes
		if p.NaiveMS > 0 {
			p.Speedup = p.NaiveMS / p.IncrementMS
		}
		p.HeapAllocPeak = heapPeak(func() {
			window.RunIncremental(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds)
		})
		out.Points = append(out.Points, p)
	}
	return out
}

// SpillSweep 固定数据，扫描内存预算，展示落盘路径的内存/耗时权衡。
func SpillSweep(n int, budgets []int64, kinds []window.AggKind) (Series, window.SpillConfig) {
	spec := data.Spec{SmallParts: 1, SmallPerPart: n, TieRatio: 0.3,
		NullKeyRatio: 0.02, NullValRatio: 0.05, Merchants: n/4 + 8, Seed: 777}
	rows := data.Generate(spec)
	fs := window.FrameSpec{
		Mode:  window.Rows,
		Start: window.Bound{Kind: window.OffsetPreceding, RowOffset: 2000},
		End:   window.Bound{Kind: window.OffsetFollowing, RowOffset: 2000},
	}
	out := Series{Name: "内存预算扫描 (单分区 " + itoa(n) + " 行)", XAxis: "状态内存预算（字节）"}
	base := window.SpillConfig{BlockRows: 1024, MaxCachedBlocks: 6, DistinctCap: n/2 + 16}
	for _, budget := range budgets {
		cfg := base
		cfg.MaxStateBytes = budget
		p := Point{Label: humanBytes(budget), Size: n}
		var stats window.RunStats
		p.IncrementMS = timedRun(func() {
			_, stats, _ = window.RunSpill(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds, cfg)
		})
		p.StateBytes, p.SpillBytes, p.SpilledParts = stats.StateBytes, stats.SpillBytes, stats.SpilledParts
		p.HeapAllocPeak = heapPeak(func() {
			window.RunSpill(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, kinds, cfg)
		})
		out.Points = append(out.Points, p)
	}
	return out, base
}

func frameOf(mode window.FrameMode, w int) window.FrameSpec {
	cur := window.Bound{Kind: window.CurrentRow}
	if mode == window.Rows {
		return window.FrameSpec{
			Mode:  mode,
			Start: window.Bound{Kind: window.OffsetPreceding, RowOffset: w},
			End:   cur,
		}
	}
	return window.FrameSpec{
		Mode:  mode,
		Start: window.Bound{Kind: window.OffsetPreceding, ValOffset: float64(w)},
		End:   cur,
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}

func humanBytes(n int64) string {
	const u = 1024
	if n < u {
		return itoa(int(n)) + "B"
	}
	div, exp := int64(u), 0
	for d := n / u; d >= u; d /= u {
		div *= u
		exp++
	}
	return itoa(int(n/div)) + []string{"KB", "MB", "GB"}[exp]
}
