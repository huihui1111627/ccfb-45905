package windowop

import (
	"math"
	"testing"
)

func nearlyEqual(a, b NullFloat64) bool {
	if a.Valid != b.Valid {
		return false
	}
	if !a.Valid {
		return true
	}
	if a.F == b.F {
		return true
	}
	tol := 1e-9 * math.Max(1, math.Max(math.Abs(a.F), math.Abs(b.F)))
	return math.Abs(a.F-b.F) <= tol
}

// frameTemplates 覆盖所有合法边界组合的代表性帧定义。
func frameTemplates() []FrameSpec {
	return []FrameSpec{
		// ROWS
		{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}},
		{RowsFrame, FrameBound{Kind: CurrentRow}, FrameBound{Kind: UnboundedFollowing}},
		{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: UnboundedFollowing}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 3}, FrameBound{Kind: CurrentRow}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 3}, FrameBound{Kind: Following, Offset: 2}},
		{RowsFrame, FrameBound{Kind: CurrentRow}, FrameBound{Kind: Following, Offset: 3}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 100}, FrameBound{Kind: Following, Offset: 100}}, // 帧大于分区
		{RowsFrame, FrameBound{Kind: Following, Offset: 1}, FrameBound{Kind: Following, Offset: 4}},
		{RowsFrame, FrameBound{Kind: Preceding, Offset: 4}, FrameBound{Kind: Preceding, Offset: 1}},
		// RANGE
		{RangeFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}},
		{RangeFrame, FrameBound{Kind: CurrentRow}, FrameBound{Kind: UnboundedFollowing}},
		{RangeFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: UnboundedFollowing}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 5}, FrameBound{Kind: CurrentRow}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 5}, FrameBound{Kind: Following, Offset: 5}},
		{RangeFrame, FrameBound{Kind: CurrentRow}, FrameBound{Kind: Following, Offset: 7}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 1e6}, FrameBound{Kind: Following, Offset: 1e6}}, // 帧大于分区
		{RangeFrame, FrameBound{Kind: Following, Offset: 2}, FrameBound{Kind: Following, Offset: 9}},
		{RangeFrame, FrameBound{Kind: Preceding, Offset: 9}, FrameBound{Kind: Preceding, Offset: 2}},
	}
}

func orderTemplates() []OrderSpec {
	return []OrderSpec{
		{ASC, NullsLast},
		{ASC, NullsFirst},
		{DESC, NullsLast},
		{DESC, NullsFirst},
	}
}

func TestAllFramesAndAggsMatchReference(t *testing.T) {
	seeds := []int64{1, 2, 3, 7, 42, 99, 1000}
	for _, seed := range seeds {
		rows := GenerateSmall(5, 120, 0.4, 0.08, 0.1, seed)
		for _, order := range orderTemplates() {
			for _, frame := range frameTemplates() {
				if err := ValidateFrame(frame); err != nil {
					t.Fatalf("template invalid: %v", err)
				}
				ref, _, err := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
				if err != nil {
					t.Fatalf("ref run: %v", err)
				}
				inc, _, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
				if err != nil {
					t.Fatalf("inc run: %v", err)
				}
				if diff := compareResults(t, frame, order, seed, ref, inc); diff != "" {
					t.Fatal(diff)
				}
			}
		}
	}
}

func TestRandomValidFramesFuzz(t *testing.T) {
	rng := newDeterministic(12345)
	for iter := 0; iter < 200; iter++ {
		frame := randomFrame(rng)
		order := orderTemplates()[rng.Intn(4)]
		rows := GenerateSmall(3, 80+rng.Intn(120), rng.Float64(), rng.Float64()*0.2, rng.Float64()*0.2, int64(7000+iter))
		ref, _, err := RefEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if err != nil {
			t.Fatalf("ref run: %v", err)
		}
		inc, _, err := IncrementalEngine{}.Run(rows, frame, order, AllAggKinds, 0)
		if err != nil {
			t.Fatalf("inc run: %v", err)
		}
		if diff := compareResults(t, frame, order, int64(iter), ref, inc); diff != "" {
			t.Fatal(diff)
		}
	}
}

func newDeterministic(seed int64) *deterministic { return &deterministic{n: seed} }

type deterministic struct{ n int64 }

func (d *deterministic) Intn(k int) int {
	// xorshift，测试用确定性伪随机。
	x := d.n
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	d.n = x
	if x < 0 {
		x = -x
	}
	return int(x % int64(k))
}

func (d *deterministic) Float64() float64 { return float64(d.Intn(1_000_000)) / 1_000_000 }

func randomFrame(r *deterministic) FrameSpec {
	if r.Intn(2) == 0 {
		// ROWS
		mk := func(allowUnbounded bool) FrameBound {
			switch r.Intn(4) {
			case 0:
				if allowUnbounded {
					return FrameBound{Kind: UnboundedPreceding}
				}
			case 1:
				return FrameBound{Kind: Preceding, Offset: float64(1 + r.Intn(10))}
			case 2:
				return FrameBound{Kind: CurrentRow}
			case 3:
				return FrameBound{Kind: Following, Offset: float64(1 + r.Intn(10))}
			}
			return FrameBound{Kind: CurrentRow}
		}
		for tries := 0; tries < 20; tries++ {
			s, e := mk(true), mk(false)
			if s.Kind == UnboundedFollowing {
				s = FrameBound{Kind: UnboundedPreceding}
			}
			if e.Kind == UnboundedPreceding {
				e = FrameBound{Kind: CurrentRow}
			}
			f := FrameSpec{Type: RowsFrame, Start: s, End: e}
			if ValidateFrame(f) == nil {
				return f
			}
		}
		return FrameSpec{RowsFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}}
	}
	mk := func(isStart bool) FrameBound {
		switch r.Intn(5) {
		case 0:
			if isStart {
				return FrameBound{Kind: UnboundedPreceding}
			}
			return FrameBound{Kind: UnboundedFollowing}
		case 1:
			return FrameBound{Kind: Preceding, Offset: float64(1 + r.Intn(15))}
		case 2:
			return FrameBound{Kind: CurrentRow}
		case 3:
			return FrameBound{Kind: Following, Offset: float64(1 + r.Intn(15))}
		case 4:
			if isStart {
				return FrameBound{Kind: UnboundedPreceding}
			}
			return FrameBound{Kind: UnboundedFollowing}
		}
		return FrameBound{Kind: CurrentRow}
	}
	for tries := 0; tries < 20; tries++ {
		f := FrameSpec{Type: RangeFrame, Start: mk(true), End: mk(false)}
		if ValidateFrame(f) == nil {
			return f
		}
	}
	return FrameSpec{RangeFrame, FrameBound{Kind: UnboundedPreceding}, FrameBound{Kind: CurrentRow}}
}

func compareResults(t *testing.T, frame FrameSpec, order OrderSpec, seed int64, ref, inc []RowResult) string {
	t.Helper()
	if len(ref) != len(inc) {
		return "result length mismatch"
	}
	for i := range ref {
		a, b := ref[i], inc[i]
		if a.Row.ID != b.Row.ID {
			return "row id order mismatch"
		}
		if a.FrameStart != b.FrameStart || a.FrameEnd != b.FrameEnd {
			return frameMismatch(frame, order, seed, a, b, "frame bounds")
		}
		for _, k := range AllAggKinds {
			av, bv := a.Aggs[k], b.Aggs[k]
			if !nearlyEqual(av, bv) {
				return frameMismatch(frame, order, seed, a, b, "agg "+string(k))
			}
		}
	}
	return ""
}

func frameMismatch(frame FrameSpec, order OrderSpec, seed int64, a, b RowResult, what string) string {
	return "mismatch (" + what + "): seed=" + itoa(seed) +
		" frame=" + frame.Type.String() + " " + frame.Start.Kind.String() +
		".." + frame.End.Kind.String() +
		" order=" + order.Dir.String() + "/" + order.Nulls.String() +
		" rowID=" + itoa(a.Row.ID) +
		" refBounds=[" + itoa64(int64(a.FrameStart)) + "," + itoa64(int64(a.FrameEnd)) + "]" +
		" incBounds=[" + itoa64(int64(b.FrameStart)) + "," + itoa64(int64(b.FrameEnd)) + "]"
}

func itoa(i int64) string { return itoa64(i) }
func itoa64(i int64) string {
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
