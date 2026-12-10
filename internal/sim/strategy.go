package sim

import (
	"strings"
	"time"
)

// 采用策略表解耦三类防御阵塔、四类攻城妖魔（含春节瑞兽首领）、五套免费道家阵法与每周确定性五行天象词缀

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
		Damage:     36,
		CooldownMs: 1000,
		SplashRad:  2.2,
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
	"nian_boss": {
		Kind:         "nian_boss",
		MaxHP:        1120,
		SpeedTilesPs: 0.72,
		CoreDamage:   42,
		KillSpirit:   120,
		KillScore:    220,
		DispatchCost: 0, // 仅「瑞兽迎春」节庆挑战模式专属首领
	},
}

type WaveSpawn struct {
	Kind  string
	Count int
}

// CoopWavePlan 定义基础递进式天劫妖潮（1~5 波供标准协同守城，6+ 波供无尽模式平滑递进）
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

// ScaledCoopWavePlan 借鉴 xuanming「按实际参战人数动态缩放怪潮」规则：
// 1 人即刻开战且可见全部怪种（绝不强迫凑满 4 人）；每多 1 名守城城主按 +45% 平滑扩充各怪种数量，并设安全上限防移动端卡顿。
func ScaledCoopWavePlan(wave, defenderCount int) []WaveSpawn {
	base := CoopWavePlan(wave)
	if defenderCount <= 1 {
		return base
	}
	if defenderCount > 4 {
		defenderCount = 4
	}
	scalePct := 100 + (defenderCount-1)*45
	out := make([]WaveSpawn, 0, len(base))
	for _, sp := range base {
		cnt := (sp.Count*scalePct + 99) / 100
		if sp.Kind == "boss" && cnt > 5 {
			cnt = 5
		} else if cnt > 24 {
			cnt = 24
		}
		out = append(out, WaveSpawn{Kind: sp.Kind, Count: cnt})
	}
	return out
}

// FestivalBeastWavePlan 定义「瑞兽迎春」轻量 3 波节庆挑战（零体力/零门票，3 胜即永久解锁春节瑞兽徽章）
func FestivalBeastWavePlan(wave, defenderCount int) []WaveSpawn {
	if defenderCount < 1 {
		defenderCount = 1
	}
	if defenderCount > 4 {
		defenderCount = 4
	}
	extra := defenderCount - 1
	switch wave {
	case 1:
		return []WaveSpawn{{Kind: "imp", Count: 5 + extra*2}, {Kind: "golem", Count: 1 + extra}}
	case 2:
		return []WaveSpawn{{Kind: "golem", Count: 3 + extra}, {Kind: "imp", Count: 6 + extra*2}}
	default:
		return []WaveSpawn{{Kind: "nian_boss", Count: 1}, {Kind: "imp", Count: 4 + extra*2}, {Kind: "golem", Count: 2 + extra}}
	}
}

// FormationSpec 定义借鉴自 xuanming 的五套免费道家护城阵法（全员 0 氪免费切换，零数值售卖）
type FormationSpec struct {
	ID          string `json:"formationId"`
	Name        string `json:"name"`
	Element     string `json:"element"`     // metal | earth | wood | water | fire
	CountersID  string `json:"countersId"`  // PvP 五行 5% 轻克制目标
	Description string `json:"description"`
}

var FormationCatalog = []FormationSpec{
	{
		ID:          "tianfu",
		Name:        "天覆阵（金）",
		Element:     "metal",
		CountersID:  "dizai",
		Description: "雷霆阵塔伤害 +15%、射程 +0.5 格（演武克地载阵）",
	},
	{
		ID:          "dizai",
		Name:        "地载阵（土）",
		Element:     "earth",
		CountersID:  "fengyang",
		Description: "开局赐 40 点玄玉城防盾、城防受击减伤 10%（演武克风扬阵）",
	},
	{
		ID:          "fengyang",
		Name:        "风扬阵（木）",
		Element:     "wood",
		CountersID:  "yunchui",
		Description: "全阵塔攻速 +20%、全队每秒额外回灵 +2（演武克云垂阵）",
	},
	{
		ID:          "yunchui",
		Name:        "云垂阵（水）",
		Element:     "water",
		CountersID:  "huyi",
		Description: "寒水减速时长 +35%、主动护城阵法灵力消耗 -20%（演武克虎翼阵）",
	},
	{
		ID:          "huyi",
		Name:        "虎翼阵（火）",
		Element:     "fire",
		CountersID:  "tianfu",
		Description: "离火焚阵伤害 +25%、水火灼烧额外增伤 +15%（演武克天覆阵）",
	},
}

func NormalizeFormation(raw string) FormationSpec {
	key := strings.ToLower(strings.TrimSpace(raw))
	for _, f := range FormationCatalog {
		if f.ID == key {
			return f
		}
	}
	return FormationCatalog[0]
}

// FormationCounterPct 返回 PvP 攻防演武中的五行阵法轻克制（严格 5% 轻博弈，绝不破坏公平）
func FormationCounterPct(attackerFormation, defenderFormation string) int {
	a := NormalizeFormation(attackerFormation)
	d := NormalizeFormation(defenderFormation)
	if a.CountersID == d.ID {
		return 5
	}
	return 0
}

// WeeklyAffixSpec 借鉴 xuanming boss_trial_weekly_affix_rules：全服每周一 UTC+8 05:00 确定性自动轮换，零新肝度
type WeeklyAffixSpec struct {
	AffixID        string `json:"affixId"`
	Element        string `json:"element"`
	Title          string `json:"title"`
	PlayerBoost    string `json:"playerBoost"`
	EnemyTwist     string `json:"enemyTwist"`
	WeekIndex      int64  `json:"weekIndex"`
	NextRotateUnix int64  `json:"nextRotateUnix"`
}

var weeklyAffixPool = []WeeklyAffixSpec{
	{
		AffixID:     "metal",
		Element:     "metal",
		Title:       "金·锋芒破阵周",
		PlayerBoost: "雷霆阵塔伤害 +15%，水雷感电额外破甲",
		EnemyTwist:  "妖魔入场自带 +10% 金甲血量",
	},
	{
		AffixID:     "wood",
		Element:     "wood",
		Title:       "木·灵脉涤尘周",
		PlayerBoost: "施放任意主动护城技返还 12 点灵力",
		EnemyTwist:  "重甲石傀与妖将每 5 秒回复 3% 气血",
	},
	{
		AffixID:     "water",
		Element:     "water",
		Title:       "水·蓄势聚灵周",
		PlayerBoost: "寒水减速 +25% 且主动技能灵力消耗 -20%",
		EnemyTwist:  "妖潮行进速度 +8%",
	},
	{
		AffixID:     "fire",
		Element:     "fire",
		Title:       "火·烈焰连携周",
		PlayerBoost: "离火焚阵伤害 +20%，灼烧爆发大幅增强",
		EnemyTwist:  "妖将与瑞兽血量低于 60% 时提前狂暴提速 +18%",
	},
	{
		AffixID:     "earth",
		Element:     "earth",
		Title:       "土·玄玉守御周",
		PlayerBoost: "护城结界额外赋予 35 点玄玉护盾且结界期全塔增伤 +10%",
		EnemyTwist:  "妖魔撞击城防伤害 +10%",
	},
}

// ResolveWeeklyWuxingAffix 按 UTC+8 周一 05:00（= UTC 周日 21:00）全服确定性轮换本周五行天象词缀
func ResolveWeeklyWuxingAffix(now time.Time) WeeklyAffixSpec {
	const (
		daySec               int64 = 86400
		weekSec              int64 = 7 * daySec
		firstMonday05Utc8Sec int64 = 3*daySec + 21*3600 // 1970-01-04 21:00 UTC = 1970-01-05 05:00 UTC+8
	)
	nowSec := now.Unix()
	if nowSec < firstMonday05Utc8Sec {
		res := weeklyAffixPool[0]
		res.WeekIndex = 1
		res.NextRotateUnix = firstMonday05Utc8Sec
		return res
	}
	weekIdx := (nowSec - firstMonday05Utc8Sec) / weekSec
	res := weeklyAffixPool[int(weekIdx%int64(len(weeklyAffixPool)))]
	res.WeekIndex = weekIdx + 1
	res.NextRotateUnix = firstMonday05Utc8Sec + (weekIdx+1)*weekSec
	return res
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

// BlessingCatalog 融合原基础祝福与借鉴自 xuanming 五行幻境 V2 的 5 枚「机制改造型五行奇策」（0 数值付费）
var BlessingCatalog = []BlessingSpec{
	{BlessingID: "boon_metal_splash", Title: "金奇策·暴击溅射", Description: "雷霆阵塔命中时向附近另 1 名妖魔溅射 40% 真实雷伤"},
	{BlessingID: "boon_wood_spread", Title: "木奇策·寒毒传染", Description: "处于减速状态的妖魔阵亡时，将 2 秒减速传染给周围妖魔"},
	{BlessingID: "boon_water_echo", Title: "水奇策·灵术回响", Description: "全队每施放第 3 次主动阵法技，免费额外触发 55% 效果回响"},
	{BlessingID: "boon_fire_shield_blast", Title: "火奇策·破盾焚天", Description: "护城结界或玄玉护盾碎裂/结束时，对全场妖魔造成 120 点范围真伤"},
	{BlessingID: "boon_earth_clutch_shield", Title: "土奇策·危急玄盾", Description: "本局城防首次跌破 35% 时，自动触发 60 点玄玉护盾与 3 秒结界"},
	{BlessingID: "thunder_chain", Title: "五雷引电", Description: "雷霆阵塔命中寒水减速目标时，感电爆伤提升至 +60%"},
	{BlessingID: "water_frost", Title: "玄冰凝滞", Description: "寒水减速时长 +40%，减速覆盖范围扩大"},
	{BlessingID: "fire_blazing", Title: "离火燎原", Description: "离火焚阵伤害 +30%，命中减速目标触发强效灼烧"},
	{BlessingID: "spirit_spring", Title: "灵泉涌动", Description: "全队守城城主立即回复 45 灵力，后续每秒回复额外 +2"},
	{BlessingID: "jade_bastion", Title: "玄玉护城", Description: "立即修复城防 55 耐久，且护城结界额外延长 3 秒"},
	{BlessingID: "fortune_gold", Title: "招财纳吉", Description: "本局战后国库赏银与荣誉额外 +20%（喜庆加彩！）"},
}

// PickTwoBlessings 根据种子从尚未选中的道家奇策/祝福中挑出 2 个供全队二选一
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

// PvpBanTargets 定义 PvP 演武 15 秒同步暗 Ban 允许封禁的战术目标（基础 3 座阵塔永久豁免，绝不把玩家禁成白板）
var PvpBanTargets = map[string]string{
	"shield":    "护城结界",
	"repair":    "紧急抢修",
	"reinforce": "灵力驰援",
	"golem":     "重甲石傀",
	"boss":      "天劫妖将",
}

func IsBannablePvpTarget(id string) bool {
	_, ok := PvpBanTargets[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

// PvpRatingSpreadLimit 借鉴 xuanming rated_spread.go：等待时间逐级放宽 Elo 容差，久等仍严守 300 分硬上限防炸鱼
func PvpRatingSpreadLimit(waitSec int) int {
	if waitSec < 10 {
		return 100
	}
	if waitSec < 20 {
		return 200
	}
	return 300
}
