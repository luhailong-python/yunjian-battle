package sim

// 采用策略表解耦三类防御阵塔与三类攻城妖魔数值行为，避免在 Actor 模拟循环中堆砌硬编码分支

type TowerSpec struct {
	Kind       string
	Cost       int
	Range      float64
	Damage     int
	CooldownMs int
	SplashRad  float64
	SlowMs     int
}

type EnemySpec struct {
	Kind         string
	MaxHP        int
	SpeedTilesPs float64
	CoreDamage   int
	KillSpirit   int
	KillScore    int
	DispatchCost int
}

var TowerCatalog = map[string]TowerSpec{
	"thunder": {
		Kind:       "thunder",
		Cost:       40,
		Range:      4.5,
		Damage:     46,
		CooldownMs: 750,
		SplashRad:  0,
		SlowMs:     0,
	},
	"water": {
		Kind:       "water",
		Cost:       35,
		Range:      4.0,
		Damage:     18,
		CooldownMs: 1000,
		SplashRad:  1.8,
		SlowMs:     2600,
	},
	"fire": {
		Kind:       "fire",
		Cost:       45,
		Range:      3.8,
		Damage:     30,
		CooldownMs: 1100,
		SplashRad:  2.0,
		SlowMs:     0,
	},
}

var EnemyCatalog = map[string]EnemySpec{
	"imp": {
		Kind:         "imp",
		MaxHP:        80,
		SpeedTilesPs: 2.3,
		CoreDamage:   6,
		KillSpirit:   14,
		KillScore:    15,
		DispatchCost: 22,
	},
	"golem": {
		Kind:         "golem",
		MaxHP:        240,
		SpeedTilesPs: 1.15,
		CoreDamage:   16,
		KillSpirit:   26,
		KillScore:    35,
		DispatchCost: 42,
	},
	"boss": {
		Kind:         "boss",
		MaxHP:        760,
		SpeedTilesPs: 0.85,
		CoreDamage:   36,
		KillSpirit:   75,
		KillScore:    120,
		DispatchCost: 85,
	},
}

type WaveSpawn struct {
	Kind  string
	Count int
}

// CoopWavePlan 定义递进式天劫妖潮（1~5 波供标准协同守城，6+ 波供无尽模式平滑递进）
func CoopWavePlan(wave int) []WaveSpawn {
	switch wave {
	case 1:
		return []WaveSpawn{{Kind: "imp", Count: 5}}
	case 2:
		return []WaveSpawn{{Kind: "imp", Count: 6}, {Kind: "golem", Count: 2}}
	case 3:
		return []WaveSpawn{{Kind: "imp", Count: 6}, {Kind: "golem", Count: 4}}
	case 4:
		return []WaveSpawn{{Kind: "golem", Count: 4}, {Kind: "imp", Count: 6}, {Kind: "boss", Count: 1}}
	case 5:
		return []WaveSpawn{{Kind: "golem", Count: 4}, {Kind: "boss", Count: 2}, {Kind: "imp", Count: 6}}
	default:
		extra := wave - 5
		if extra > 12 {
			extra = 12
		}
		return []WaveSpawn{
			{Kind: "golem", Count: 4 + extra/2},
			{Kind: "boss", Count: 2 + extra/3},
			{Kind: "imp", Count: 6 + extra},
		}
	}
}

// NormalizeRoomAffix 校验并返回规范的房间词缀 ID 与中文展示名（纯趣味变体，零氪金数值）
func NormalizeRoomAffix(raw string) (string, string) {
	switch raw {
	case "wealth_rain":
		return "wealth_rain", "招财天降（击杀灵力+20% · 赏银+25%）"
	case "thunder_storm":
		return "thunder_storm", "天雷劫域（水雷感电+25% · 妖潮提速15%）"
	default:
		return "normal", "风调雨顺（标准均衡节奏）"
	}
}

type BlessingSpec struct {
	BlessingID  string
	Title       string
	Description string
}

// BlessingCatalog 定义局内每波结束后的轻度 Roguelite 二选一道家祝福（纯策略趣味，零氪金数值）
var BlessingCatalog = []BlessingSpec{
	{BlessingID: "thunder_chain", Title: "五雷引电", Description: "雷霆阵塔命中寒水减速目标时，感电爆伤提升至 +60%"},
	{BlessingID: "water_frost", Title: "玄冰凝滞", Description: "寒水减速时长 +40%，减速覆盖范围扩大"},
	{BlessingID: "fire_blazing", Title: "离火燎原", Description: "离火焚阵伤害 +30%，命中减速目标触发强效灼烧"},
	{BlessingID: "spirit_spring", Title: "灵泉涌动", Description: "全队守城城主立即回复 45 灵力，后续每秒回复额外 +2"},
	{BlessingID: "jade_bastion", Title: "玄玉护城", Description: "立即修复城防 55 耐久，且护城结界额外延长 3 秒"},
	{BlessingID: "fortune_gold", Title: "招财纳吉", Description: "本局战后国库赏银与荣誉额外 +20%（喜庆加彩！）"},
}

// PickTwoBlessings 根据种子从尚未选中的道家祝福中挑出 2 个供全队二选一
func PickTwoBlessings(seed int64, active map[string]bool) []BlessingSpec {
	pool := make([]BlessingSpec, 0, len(BlessingCatalog))
	for _, b := range BlessingCatalog {
		if !active[b.BlessingID] {
			pool = append(pool, b)
		}
	}
	if len(pool) < 2 {
		pool = append([]BlessingSpec(nil), BlessingCatalog...)
	}
	if seed < 0 {
		seed = -seed
	}
	i1 := int(seed % int64(len(pool)))
	i2 := (i1 + 1 + int((seed/7)%int64(len(pool)-1))) % len(pool)
	if i2 == i1 {
		i2 = (i1 + 1) % len(pool)
	}
	return []BlessingSpec{pool[i1], pool[i2]}
}
