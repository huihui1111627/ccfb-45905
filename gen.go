package windowop

import (
	"math/rand"
)

// GenSpec 数据生成规格。
type GenSpec struct {
	// SmallPartitions 普通小分区数量与各自行数范围。
	SmallPartitions int
	SmallMinRows    int
	SmallMaxRows    int
	// HugePartitions 超大分区数量与行数（模拟几百万笔交易的商户账号）。
	HugePartitions []int
	// TieRatio 同时间戳比例：该比例的行会被压到同一批时间戳上。
	TieRatio float64
	// NullKeyRatio 排序键（时间）为 NULL 的比例。
	NullKeyRatio float64
	// NullValueRatio 度量值为 NULL 的比例。
	NullValueRatio float64
	// DistinctMerchants 去重对象的基数（小基数保证去重计数有意义）。
	DistinctMerchants int
	// TimeSpan 时间戳取值范围（整数时间单位）。
	TimeSpan int
	Seed     int64
}

// DefaultGenSpec 默认造数规格：若干小分区 + 两个超大分区，大量同时间戳与 NULL。
func DefaultGenSpec() GenSpec {
	return GenSpec{
		SmallPartitions:   8,
		SmallMinRows:      200,
		SmallMaxRows:      2000,
		HugePartitions:    []int{1_200_000, 3_000_000},
		TieRatio:          0.35,
		NullKeyRatio:      0.02,
		NullValueRatio:    0.05,
		DistinctMerchants: 400,
		TimeSpan:          100_000,
		Seed:              20261130,
	}
}

// Generate 按规格造数。返回的行 ID 全局唯一；时间戳大致有序但故意不保证完全有序，
// 以验证引擎自身的排序。
func Generate(spec GenSpec) []Row {
	rng := rand.New(rand.NewSource(spec.seed()))
	var rows []Row
	var id int64

	emit := func(partition, n int) {
		// 先造一批"锚点时间戳"，同时间戳的行复用锚点。
		anchors := make([]int, 0, 64)
		for k := 0; k < 64; k++ {
			anchors = append(anchors, rng.Intn(spec.TimeSpan))
		}
		base := make([]int, n)
		for j := 0; j < n; j++ {
			if rng.Float64() < spec.TieRatio {
				base[j] = anchors[rng.Intn(len(anchors))]
			} else {
				base[j] = rng.Intn(spec.TimeSpan)
			}
		}
		// 大致有序：局部打乱，保留全局时间趋势。
		for j := 1; j < n; j++ {
			if rng.Float64() < 0.05 {
				k := j - rng.Intn(1+min(j, 32))
				base[j], base[k] = base[k], base[j]
			}
		}
		for j := 0; j < n; j++ {
			r := Row{
				ID:        id,
				Partition: partition,
				Merchant:  int64(rng.Intn(spec.DistinctMerchants)),
			}
			id++
			if rng.Float64() < spec.NullKeyRatio {
				r.KeyNull = true
			} else {
				r.OrderKey = float64(base[j])
			}
			if rng.Float64() < spec.NullValueRatio {
				r.Value = NullFloat64{}
			} else {
				// 金额：对数正态风格，取两位小数。
				v := rng.ExpFloat64()*500 + 1
				r.Value = NullFloat64{F: float64(int(v*100)) / 100, Valid: true}
			}
			if rng.Float64() < spec.NullValueRatio/3 {
				r.Merchant = -1 // NULL 商户
			}
			rows = append(rows, r)
		}
	}

	pid := 0
	for k := 0; k < spec.SmallPartitions; k++ {
		n := spec.SmallMinRows
		if spec.SmallMaxRows > spec.SmallMinRows {
			n += rng.Intn(spec.SmallMaxRows - spec.SmallMinRows)
		}
		emit(pid, n)
		pid++
	}
	for _, n := range spec.HugePartitions {
		emit(pid, n)
		pid++
	}
	return rows
}

func (s GenSpec) seed() int64 {
	if s.Seed == 0 {
		return 1
	}
	return s.Seed
}

// GenerateSmall 为正确性测试造小规模数据（参数可被测试覆盖）。
func GenerateSmall(nPartitions, rowsPerPart int, tieRatio, nullKey, nullVal float64, seed int64) []Row {
	spec := GenSpec{
		SmallPartitions:   nPartitions,
		SmallMinRows:      rowsPerPart,
		SmallMaxRows:      rowsPerPart,
		HugePartitions:    nil,
		TieRatio:          tieRatio,
		NullKeyRatio:      nullKey,
		NullValueRatio:    nullVal,
		DistinctMerchants: 12,
		TimeSpan:          40,
		Seed:              seed,
	}
	return Generate(spec)
}
