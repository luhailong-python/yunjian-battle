package domain

// 独立多人守城与演武战服协议模型（与 proto/yunjian/defense.proto 及客户端严格对齐）

type GridCoord struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type CitySynergy struct {
	ThunderHastePct  int `json:"thunderHastePct"`  // 0..25
	WaterSlowPct     int `json:"waterSlowPct"`     // 0..25
	RepairBoostPct   int `json:"repairBoostPct"`   // 0..35
	StartSpiritBonus int `json:"startSpiritBonus"` // 0..60
	MaxHpBonus       int `json:"maxHpBonus"`       // 0..120
}

type BlessingOption struct {
	BlessingID  string `json:"blessingId"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type CreateDefenseRoomRequest struct {
	Mode          string      `json:"mode"` // coop_wave | endless_wave | pvp_duel
	RoomAffix     string      `json:"roomAffix,omitempty"` // normal | wealth_rain | thunder_storm
	CityID        string      `json:"cityId"`
	CityName      string      `json:"cityName"`
	GridWidth     int         `json:"gridWidth"`
	GridHeight    int         `json:"gridHeight"`
	PowerBonus    int         `json:"powerBonus"` // 0..100
	WaterBonus    int         `json:"waterBonus"` // 0..100
	Synergy       CitySynergy `json:"synergy"`
	SharedThemeID string      `json:"sharedThemeId,omitempty"` // 房主/队友纯视觉主题共享（0 数值加成）
	RoadPath      []GridCoord `json:"roadPath,omitempty"`
}

type DefenseRoomSummary struct {
	RoomID        string `json:"roomId"`
	InviteCode    string `json:"inviteCode"`
	Mode          string `json:"mode"` // coop_wave | endless_wave | pvp_duel
	RoomAffix     string `json:"roomAffix"`
	CityID        string `json:"cityId"`
	CityName      string `json:"cityName"`
	HostPlayerID  string `json:"hostPlayerId"`
	HostName      string `json:"hostName"`
	SharedThemeID string `json:"sharedThemeId,omitempty"`
	SharedThemeBy string `json:"sharedThemeBy,omitempty"`
	Status        string `json:"status"` // waiting | running | finished
	CurrentWave   int    `json:"currentWave"`
	MaxWaves      int    `json:"maxWaves"`
	CityHP        int    `json:"cityHp"`
	MaxCityHP     int    `json:"maxCityHp"`
	DefenderCount int    `json:"defenderCount"`
	AttackerCount int    `json:"attackerCount"`
}

type CreateDefenseRoomResponse struct {
	Ok    bool                `json:"ok"`
	Error string              `json:"error,omitempty"`
	Room  *DefenseRoomSummary `json:"room,omitempty"`
	WsURL string              `json:"wsUrl,omitempty"`
}

type ListDefenseRoomsResponse struct {
	Ok    bool                 `json:"ok"`
	Error string               `json:"error,omitempty"`
	Rooms []DefenseRoomSummary `json:"rooms"`
}

type DefensePlayer struct {
	PlayerID    string `json:"playerId"`
	Nickname    string `json:"nickname"`
	AvatarID    string `json:"avatarId"`
	Team        string `json:"team"` // defender | attacker
	Spirit      int    `json:"spirit"`
	Score       int    `json:"score"`
	IsCommander bool   `json:"isCommander"`
}

type DefenseTower struct {
	TowerID   string `json:"towerId"`
	Kind      string `json:"kind"` // thunder | water | fire
	X         int    `json:"x"`
	Y         int    `json:"y"`
	Level     int    `json:"level"`
	OwnerID   string `json:"ownerId"`
	OwnerName string `json:"ownerName"`
}

type DefenseEnemy struct {
	EnemyID   string  `json:"enemyId"`
	Kind      string  `json:"kind"` // imp | golem | boss
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	HP        int     `json:"hp"`
	MaxHP     int     `json:"maxHp"`
	Slowed    bool    `json:"slowed"`
	PathIndex int     `json:"pathIndex"`
}

type AttackEffect struct {
	Kind   string  `json:"kind"` // thunder | water | fire | combo_shock | combo_scorch | shield | repair | reinforce
	FromX  float64 `json:"fromX"`
	FromY  float64 `json:"fromY"`
	ToX    float64 `json:"toX"`
	ToY    float64 `json:"toY"`
	Damage int     `json:"damage,omitempty"`
}

type BattleStateSnapshot struct {
	RoomID              string           `json:"roomId"`
	InviteCode          string           `json:"inviteCode"`
	Mode                string           `json:"mode"`
	RoomAffix           string           `json:"roomAffix"`
	RoomAffixLabel      string           `json:"roomAffixLabel,omitempty"`
	CityID              string           `json:"cityId"`
	CityName            string           `json:"cityName"`
	SharedThemeID       string           `json:"sharedThemeId,omitempty"`
	SharedThemeBy       string           `json:"sharedThemeBy,omitempty"`
	Status              string           `json:"status"` // waiting | running | finished
	CurrentWave         int              `json:"currentWave"`
	MaxWaves            int              `json:"maxWaves"`
	RemainingSeconds    int              `json:"remainingSeconds"`
	CityHP              int              `json:"cityHp"`
	MaxCityHP           int              `json:"maxCityHp"`
	ShieldSeconds       int              `json:"shieldSeconds"`
	ReinforceSeconds    int              `json:"reinforceSeconds"`
	TotalKills          int              `json:"totalKills"`
	ComboCount          int              `json:"comboCount"`
	BlessingRerollsLeft int              `json:"blessingRerollsLeft"`
	PendingBlessings    []BlessingOption `json:"pendingBlessings,omitempty"`
	ActiveBlessings     []string         `json:"activeBlessings,omitempty"`
	SynergySummary      []string         `json:"synergySummary,omitempty"`
	RoadPath            []GridCoord      `json:"roadPath"`
	Players             []DefensePlayer  `json:"players"`
	Towers              []DefenseTower   `json:"towers"`
	Enemies             []DefenseEnemy   `json:"enemies"`
	Effects             []AttackEffect   `json:"effects"`
}

type DefenseWsEnvelope struct {
	Type        string `json:"type"`
	Seq         int64  `json:"seq"`
	RoomID      string `json:"roomId"`
	PayloadJSON string `json:"payloadJson"`
}

type PlaceTowerPayload struct {
	Kind string `json:"kind"` // thunder | water | fire
	X    int    `json:"x"`
	Y    int    `json:"y"`
}

type CastSkillPayload struct {
	Skill string `json:"skill"` // shield | repair | reinforce
	X     int    `json:"x"`
	Y     int    `json:"y"`
}

type DispatchAssaultPayload struct {
	Kind  string `json:"kind"` // imp | golem | boss
	Count int    `json:"count"`
}

type SwitchTeamPayload struct {
	Team string `json:"team"` // defender | attacker
}

type ChooseBlessingPayload struct {
	BlessingID string `json:"blessingId"`
}

type RerollBlessingPayload struct {
	UsedAdFreeCard bool `json:"usedAdFreeCard"`
}

type QuickEmotePayload struct {
	SenderID   string `json:"senderId,omitempty"`
	SenderName string `json:"senderName,omitempty"`
	AvatarID   string `json:"avatarId,omitempty"`
	EmoteID    string `json:"emoteId"` // fortune | cheer | thunder_water | salute
	Label      string `json:"label,omitempty"`
	SentAtUnix int64  `json:"sentAtUnix,omitempty"`
}

type MatchResultEvent struct {
	MatchID         string `json:"matchId"`
	RoomID          string `json:"roomId"`
	Mode            string `json:"mode"`
	CityID          string `json:"cityId"`
	DefenderVictory bool   `json:"defenderVictory"`
	WinnerTeam      string `json:"winnerTeam"`
	WavesCleared    int    `json:"wavesCleared"`
	TotalKills      int    `json:"totalKills"`
	RewardSilver    int64  `json:"rewardSilver"`
	RewardHonor     int    `json:"rewardHonor"`
	SummaryText     string `json:"summaryText"`
}

type DefenseSettleCallback struct {
	MatchID      string `json:"matchId"`
	CityID       string `json:"cityId"`
	Mode         string `json:"mode"`
	Victory      bool   `json:"victory"`
	WavesCleared int    `json:"wavesCleared"`
	RewardSilver int64  `json:"rewardSilver"`
	RewardHonor  int    `json:"rewardHonor"`
	Headline     string `json:"headline"`
	Signature    string `json:"signature"`
}

type ErrorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
