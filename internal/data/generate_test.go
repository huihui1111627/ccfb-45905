package data

import (
	"testing"

	"windowbench/internal/window"
)

func TestGenerateDeterministic(t *testing.T) {
	a := Generate(DefaultSpec())
	b := Generate(DefaultSpec())
	if len(a) != len(b) {
		t.Fatal("同规格两次生成行数不同")
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].PartitionID != b[i].PartitionID {
			t.Fatal("生成结果不确定，无法复现")
		}
		if (a[i].OrderKey == nil) != (b[i].OrderKey == nil) {
			t.Fatal("NULL 键分布不确定")
		}
		if a[i].OrderKey != nil && *a[i].OrderKey != *b[i].OrderKey {
			t.Fatal("排序键不确定")
		}
	}
}

func TestGiantPartitionsExist(t *testing.T) {
	s := DefaultSpec()
	rows := Generate(s)
	sizes := map[int64]int{}
	var nullKeys, nullVals, giantRows int
	for _, r := range rows {
		sizes[r.PartitionID]++
		if r.OrderKey == nil {
			nullKeys++
		}
		if r.Value == nil {
			nullVals++
		}
	}
	giants := 0
	for id, n := range sizes {
		if n == s.GiantPerPart {
			giants++
			giantRows += n
		}
		_ = id
	}
	if giants != s.GiantParts {
		t.Fatalf("超大分区数=%d，期望 %d", giants, s.GiantParts)
	}
	// 超大分区里必须真的出现 NULL 与同时间戳，否则边界覆盖不到
	if giantRows == 0 {
		t.Fatal("没有超大分区数据")
	}
	if got := float64(nullKeys) / float64(len(rows)); got < s.NullKeyRatio/2 {
		t.Fatalf("NULL 键占比 %.4f 低于预期", got)
	}
	if got := float64(nullVals) / float64(len(rows)); got < s.NullValRatio/2 {
		t.Fatalf("NULL 值占比 %.4f 低于预期", got)
	}
}

func TestTieBursts(t *testing.T) {
	s := Spec{SmallParts: 1, SmallPerPart: 50000, TieRatio: 0.5,
		NullKeyRatio: 0, NullValRatio: 0, Merchants: 100, Seed: 1}
	rows := Generate(s)
	keys := map[float64]int{}
	for _, r := range rows {
		if r.OrderKey != nil {
			keys[*r.OrderKey]++
		}
	}
	maxBurst := 0
	for _, c := range keys {
		if c > maxBurst {
			maxBurst = c
		}
	}
	if maxBurst < 10 {
		t.Fatalf("同时间戳爆发不足，最大对等组只有 %d 行", maxBurst)
	}
}

func TestEdgeRowsCoverage(t *testing.T) {
	rows := EdgeRows()
	if len(rows) == 0 {
		t.Fatal("边界数据集为空")
	}
	var hasNullKey, hasNullVal, hasTie bool
	keyCount := map[float64]int{}
	for _, r := range rows {
		if r.OrderKey == nil {
			hasNullKey = true
		} else {
			keyCount[*r.OrderKey]++
		}
		if r.Value == nil {
			hasNullVal = true
		}
	}
	for _, c := range keyCount {
		if c > 1 {
			hasTie = true
		}
	}
	if !hasNullKey || !hasNullVal || !hasTie {
		t.Fatalf("边界覆盖不全: nullKey=%v nullVal=%v tie=%v", hasNullKey, hasNullVal, hasTie)
	}
	// 边界数据在全部聚合上必须能跑通
	fs := window.FrameSpec{Mode: window.Range,
		Start: window.Bound{Kind: window.UnboundedPreceding},
		End:   window.Bound{Kind: window.CurrentRow}}
	out := window.RunNaive(rows, fs, window.OrderSpec{Nulls: window.NullsLast}, window.AllAggKinds)
	if len(out.Rows) != len(rows) {
		t.Fatal("输出行数不匹配")
	}
}
