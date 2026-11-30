// Package data 生成确定性的合成交易数据：
// 若干普通分区 + 几个百万行级超大分区 + 同时间戳爆发 + NULL 值。
package data

import (
	"math"
	"math/rand"

	"windowbench/internal/window"
)

// Spec 描述一份数据集。
type Spec struct {
	SmallParts   int     // 普通分区数
	SmallPerPart int     // 每个普通分区的行数
	GiantParts   int     // 超大分区数
	GiantPerPart int     // 每个超大分区的行数
	TieRatio     float64 // 同时间戳爆发占比
	NullKeyRatio float64 // 排序键为 NULL 的行占比
	NullValRatio float64 // 金额为 NULL 的行占比
	Merchants    int     // 商户号基数
	Seed         int64
}

// DefaultSpec 主基准使用的数据集规格。
func DefaultSpec() Spec {
	return Spec{
		SmallParts:   20,
		SmallPerPart: 20000,
		GiantParts:   3,
		GiantPerPart: 1_000_000,
		TieRatio:     0.35,
		NullKeyRatio: 0.02,
		NullValRatio: 0.05,
		Merchants:    5000,
		Seed:         20261201,
	}
}

// Generate 按规格生成全部行，ID 全局唯一且从 1 开始。
func Generate(s Spec) []window.Row {
	rng := rand.New(rand.NewSource(s.Seed))
	_ = rng
	rows := make([]window.Row, 0, s.SmallParts*s.SmallPerPart+s.GiantParts*s.GiantPerPart)
	var id int64 = 1

	for p := 0; p < s.SmallParts+s.GiantParts; p++ {
		n := s.SmallPerPart
		if p >= s.SmallParts {
			n = s.GiantPerPart
		}
		partID := int64(p + 1)
		// 每个分区独立随机源，保证同规格可复现
		prng := rand.New(rand.NewSource(s.Seed + int64(p)*1_000_003))
		baseTS := float64(p) * 1e6
		for i := 0; i < n; i++ {
			r := window.Row{ID: id, PartitionID: partID, DistinctKey: int64(prng.Intn(s.Merchants)) + 1}
			id++

			if prng.Float64() < s.NullKeyRatio {
				r.OrderKey = nil
			} else {
				ts := baseTS + prng.Float64()*float64(n)*2
				// 同时间戳爆发：把一部分行压到离散的“爆发时刻”上
				if prng.Float64() < s.TieRatio {
					burst := int(prng.Float64() * float64(n) * 0.05)
					ts = baseTS + float64(burst)*100
				}
				r.OrderKey = &ts
			}
			if prng.Float64() < s.NullValRatio {
				r.Value = nil
			} else {
				// 对数正态金额，贴近真实交易金额分布
				v := math.Round(math.Exp(prng.NormFloat64()*1.2+4)*100) / 100
				r.Value = &v
			}
			rows = append(rows, r)
		}
	}
	return rows
}

// EdgeRows 构造边界语义专用小数据集，覆盖：
// 全对等键、NULL 键混排、NULL 值、窗口比分区大、空帧、全 NULL 值帧。
func EdgeRows() []window.Row {
	fp := func(v float64) *float64 { return &v }
	return []window.Row{
		// 分区 1：同键 5 行（对等组），键值有重复也有间隔
		{ID: 1, PartitionID: 1, OrderKey: fp(10), Value: fp(100), DistinctKey: 1},
		{ID: 2, PartitionID: 1, OrderKey: fp(10), Value: fp(200), DistinctKey: 2},
		{ID: 3, PartitionID: 1, OrderKey: fp(10), Value: nil, DistinctKey: 3},
		{ID: 4, PartitionID: 1, OrderKey: fp(20), Value: fp(400), DistinctKey: 1},
		{ID: 5, PartitionID: 1, OrderKey: fp(20), Value: fp(500), DistinctKey: 4},
		{ID: 6, PartitionID: 1, OrderKey: fp(30), Value: nil, DistinctKey: 2},
		{ID: 7, PartitionID: 1, OrderKey: nil, Value: fp(700), DistinctKey: 5},
		{ID: 8, PartitionID: 1, OrderKey: nil, Value: fp(800), DistinctKey: 5},

		// 分区 2：值全 NULL，验证 SUM/AVG/MIN/MAX/中位数返回 NULL 而 COUNT 为 0
		{ID: 9, PartitionID: 2, OrderKey: fp(1), Value: nil, DistinctKey: 1},
		{ID: 10, PartitionID: 2, OrderKey: fp(1), Value: nil, DistinctKey: 1},
		{ID: 11, PartitionID: 2, OrderKey: fp(2), Value: nil, DistinctKey: 2},

		// 分区 3：单行分区
		{ID: 12, PartitionID: 3, OrderKey: fp(5), Value: fp(42), DistinctKey: 9},

		// 分区 4：键全部相同（RANGE 帧永远覆盖整个分区）
		{ID: 13, PartitionID: 4, OrderKey: fp(7), Value: fp(1), DistinctKey: 1},
		{ID: 14, PartitionID: 4, OrderKey: fp(7), Value: fp(2), DistinctKey: 1},
		{ID: 15, PartitionID: 4, OrderKey: fp(7), Value: fp(3), DistinctKey: 2},
		{ID: 16, PartitionID: 4, OrderKey: fp(7), Value: fp(4), DistinctKey: 3},
	}
}
