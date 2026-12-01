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

// CoopWavePlan 定义 5 波递进式天劫妖潮（每波节拍紧凑，无冗长垃圾时间）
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
	default:
		return []WaveSpawn{{Kind: "golem", Count: 4}, {Kind: "boss", Count: 2}, {Kind: "imp", Count: 6}}
	}
}
