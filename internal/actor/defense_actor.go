package actor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"defense_node/internal/auth"
	"defense_node/internal/domain"
	"defense_node/internal/sim"
)

// Session 表示战斗服房间中的已认证 WebSocket 客户端会话
type Session struct {
	SessionID     string
	PlayerID      string
	Nickname      string
	AvatarID      string
	Team          string // defender | attacker
	SharedThemeID string // 任意队友若拥有并开启房间主题视觉共享，全队可同享视觉氛围（0 数值加成）
	Outbound      chan string
}

type roomMsg interface {
	isRoomMsg()
}

type mJoin struct{ session *Session }
type mLeave struct {
	sessionID string
	done      chan struct{}
}
type mPlaceTower struct {
	session *Session
	req     domain.PlaceTowerPayload
}
type mCastSkill struct {
	session *Session
	req     domain.CastSkillPayload
}
type mDispatchAssault struct {
	session *Session
	req     domain.DispatchAssaultPayload
}
type mSwitchTeam struct {
	session *Session
	team    string
}
type mChooseBlessing struct {
	session    *Session
	blessingID string
}
type mRerollBlessing struct {
	session *Session
}
type mSkipBlessing struct {
	session *Session
}
type mQuickEmote struct {
	session *Session
	emoteID string
}
type mWithdrawEndless struct {
	session *Session
}
type mSelectFormation struct {
	session     *Session
	formationID string
}
type mBanSkill struct {
	session *Session
	skillID string
}
type mSurrender struct {
	session *Session
}
type mStartMatch struct{ session *Session }
type mStepTicks struct {
	steps int
	done  chan struct{}
}
type mSummary struct{ reply chan domain.DefenseRoomSummary }
type mSnapshot struct{ reply chan domain.BattleStateSnapshot }
type mStop struct{ done chan struct{} }

func (mJoin) isRoomMsg()            {}
func (mLeave) isRoomMsg()           {}
func (mPlaceTower) isRoomMsg()      {}
func (mCastSkill) isRoomMsg()       {}
func (mDispatchAssault) isRoomMsg() {}
func (mSwitchTeam) isRoomMsg()      {}
func (mChooseBlessing) isRoomMsg()  {}
func (mRerollBlessing) isRoomMsg()  {}
func (mSkipBlessing) isRoomMsg()    {}
func (mQuickEmote) isRoomMsg()      {}
func (mWithdrawEndless) isRoomMsg() {}
func (mSelectFormation) isRoomMsg() {}
func (mBanSkill) isRoomMsg()        {}
func (mSurrender) isRoomMsg()       {}
func (mStartMatch) isRoomMsg()      {}
func (mStepTicks) isRoomMsg()       {}
func (mSummary) isRoomMsg()         {}
func (mSnapshot) isRoomMsg()        {}
func (mStop) isRoomMsg()            {}

type towerRuntime struct {
	data       domain.DefenseTower
	cooldownMs int
}

type enemyRuntime struct {
	data         domain.DefenseEnemy
	spec         sim.EnemySpec
	slowRemainMs int
	segProgress  float64
}

// DefenseRoomActor 独立实时战局 Actor（10 Hz 固定步长权威模拟，状态私有，兼容协同守城与 PvP 演武）
type DefenseRoomActor struct {
	roomID       string
	inbox        chan roomMsg
	stopped      chan struct{}
	stopOnce     sync.Once
	tickMs       int
	cityNodeURL  string
	tokens       *auth.TokenManager
	httpClient   *http.Client

	// 以下字段严格由 Actor 单协程独占访问
	inviteCode          string
	sharedThemeID       string
	sharedThemeBy       string
	formationVfxID      string
	puzzleID            string
	puzzleTitle         string
	isPuzzleVerify      bool
	puzzleStartSpirit   int
	totalSpiritSpent    int
	mode                string // coop_wave | endless_wave | festival_beast | pvp_duel | puzzle_challenge
	roomAffix           string // normal | wealth_rain | thunder_storm
	roomAffixLabel      string
	weeklyAffix         sim.WeeklyAffixSpec
	openBackfill        bool
	defenderFormation   string
	attackerFormation   string
	dizaiOpeningGranted bool
	coreShield          int
	clutchShieldUsed    bool
	skillCastCount      int
	woodRegenAccMs      int
	banWindowMs         int
	bannedSkills        map[string]bool
	teamBanned          map[string]bool
	telegraphCooldownMs int
	telegraphRemainMs   int
	telegraphText       string
	telegraphDmgAcc     int
	parryCount          int
	cityID              string
	cityName            string
	hostPlayerID        string
	hostName            string
	gridW               int
	gridH               int
	powerBonus          int
	waterBonus          int
	synergy             domain.CitySynergy
	synergySummary      []string
	status              string // waiting | running | finished
	currentWave         int
	maxWaves            int
	remainMs            int
	cityHP              int
	maxCityHP           int
	shieldMs            int
	reinforceMs         int
	totalKills          int
	comboCount          int
	blessingOfferedWave int
	blessingRerollsLeft int
	blessingSeed        int64
	pendingBlessings    []domain.BlessingOption
	activeBlessings     map[string]bool
	roadPath            []domain.GridCoord
	landmarks           []domain.BattleLandmarkNode
	players          map[string]*domain.DefensePlayer
	sessions         map[string]*Session
	towers           map[string]*towerRuntime
	towerAt          map[[2]int]string
	enemies          map[string]*enemyRuntime
	pendingSpawns    []string
	spawnCooldownMs  int
	waveCooldownMs   int
	spiritRegenAccMs int
	broadcastAccMs   int
	pendingEffects   []domain.AttackEffect
	seq              int64
	finishedAtUnix   atomic.Int64
	activeSessions   atomic.Int32
}

func defaultRoadPath(w, h int) []domain.GridCoord {
	y := float64(clampInt(10, 2, h-3))
	return []domain.GridCoord{
		{X: 2, Y: y},
		{X: 6, Y: y},
		{X: 10, Y: y},
		{X: 14, Y: y},
		{X: 10, Y: y - 3},
	}
}

func NewDefenseRoomActor(roomID, inviteCode, hostID, hostName string, req domain.CreateDefenseRoomRequest, tickMs int, cityNodeURL string, tokens *auth.TokenManager) *DefenseRoomActor {
	if tickMs <= 0 {
		tickMs = 100
	}
	mode := normalizeMode(req.Mode)
	affixID, affixLabel := sim.NormalizeRoomAffix(strings.ToLower(strings.TrimSpace(req.RoomAffix)))
	weeklyAffix := sim.ResolveWeeklyWuxingAffix(time.Now())
	defForm := sim.NormalizeFormation(req.FormationID)
	openBackfill := mode != "pvp_duel" && mode != "puzzle_challenge"
	if req.OpenBackfill != nil {
		openBackfill = *req.OpenBackfill && mode != "pvp_duel" && mode != "puzzle_challenge"
	}
	w, h := req.GridWidth, req.GridHeight
	if w < 12 || w > 64 {
		w = 24
	}
	if h < 12 || h > 64 {
		h = 24
	}
	powerBonus := clampInt(req.PowerBonus, 0, 100)
	waterBonus := clampInt(req.WaterBonus, 0, 100)
	syn := domain.CitySynergy{
		ThunderHastePct:  clampInt(req.Synergy.ThunderHastePct, 0, 25),
		WaterSlowPct:     clampInt(req.Synergy.WaterSlowPct, 0, 25),
		RepairBoostPct:   clampInt(req.Synergy.RepairBoostPct, 0, 35),
		StartSpiritBonus: clampInt(req.Synergy.StartSpiritBonus, 0, 60),
		MaxHpBonus:       clampInt(req.Synergy.MaxHpBonus, 0, 120),
	}
	road := req.RoadPath
	if len(road) < 2 {
		road = defaultRoadPath(w, h)
	}
	maxHP := 240 + powerBonus + waterBonus + syn.MaxHpBonus
	maxWaves := 5
	remainMs := 210000
	rerolls := 1
	banWindowMs := 0
	if mode == "endless_wave" {
		maxWaves = 99
		remainMs = 600000
		rerolls = 2
	} else if mode == "festival_beast" {
		maxWaves = 3
		remainMs = 240000
		rerolls = 1
	} else if mode == "puzzle_challenge" {
		maxWaves = 3
		remainMs = 240000
		rerolls = 0
		powerBonus = 50
		waterBonus = 50
		syn = domain.CitySynergy{}
		maxHP = 260
	}
	landmarks := make([]domain.BattleLandmarkNode, 0, len(req.Landmarks))
	if mode != "pvp_duel" {
		for i, lm := range req.Landmarks {
			if i >= 8 {
				break
			}
			k := strings.ToLower(strings.TrimSpace(lm.Kind))
			if k == "power" || k == "water" || k == "civic" {
				lm.Kind = k
				landmarks = append(landmarks, lm)
			}
		}
	}
	var synTags []string
	if mode == "pvp_duel" {
		// PvP 演武严格公平归一化：屏蔽任何城建规模或外部属性差异，纯拼布阵、阵法与派兵策略（零 Pay-to-Win）
		powerBonus = 50
		waterBonus = 50
		syn = domain.CitySynergy{}
		landmarks = nil
		affixID, affixLabel = sim.NormalizeRoomAffix("normal")
		maxHP = 320
		maxWaves = 1
		remainMs = 90000
		rerolls = 0
		banWindowMs = 15000
		synTags = []string{"演武公平归一化：攻防数值完全平衡（支持开局15秒同步暗Ban 1技与免费切阵法）"}
	} else if mode == "puzzle_challenge" {
		synTags = append(synTags, "千城演阵坊公平考题：固定灵力、零数值差、沿作者真实城池路网与阵眼破阵！")
		if len(landmarks) > 0 {
			synTags = append(synTags, fmt.Sprintf("城建实体阵眼：%d 处（邻近对应阵塔触发实体共鸣）", len(landmarks)))
		}
	} else {
		if len(landmarks) > 0 {
			synTags = append(synTags, fmt.Sprintf("城建实体阵眼：%d 处（电厂助雷+20%% / 水坊助水+35%% / 地标助火+15%%）", len(landmarks)))
		}
		if syn.ThunderHastePct > 0 {
			synTags = append(synTags, fmt.Sprintf("城池电厂：雷塔攻速+%d%%", syn.ThunderHastePct))
		}
		if syn.WaterSlowPct > 0 {
			synTags = append(synTags, fmt.Sprintf("城池水脉：寒水减速+%d%%", syn.WaterSlowPct))
		}
		if syn.RepairBoostPct > 0 {
			synTags = append(synTags, fmt.Sprintf("消防医馆：抢修回血+%d%%", syn.RepairBoostPct))
		}
		if syn.StartSpiritBonus > 0 {
			synTags = append(synTags, fmt.Sprintf("市政地标：开局灵力+%d", syn.StartSpiritBonus))
		}
		if affixID != "normal" {
			synTags = append(synTags, "房间词缀："+affixLabel)
		}
		synTags = append(synTags, fmt.Sprintf("本周天象：%s（%s）", weeklyAffix.Title, weeklyAffix.PlayerBoost))
		if mode == "festival_beast" {
			synTags = append(synTags, "瑞兽迎春：零体力零门票 · 累计3胜永久解锁春节瑞兽徽章（提前化解瑞兽重踏可获额外灵力）")
		}
	}
	initCoreShield := 0
	dizaiGranted := false
	if defForm.ID == "dizai" {
		initCoreShield = 40
		dizaiGranted = true
	}
	sharedTheme := strings.TrimSpace(req.SharedThemeID)
	sharedThemeBy := ""
	if sharedTheme == "" {
		sharedTheme = "theme_classic"
	} else if sharedTheme != "theme_classic" {
		sharedThemeBy = hostName
	}

	puzStartSpirit := req.PuzzleStartSpirit
	if puzStartSpirit < 100 || puzStartSpirit > 220 {
		puzStartSpirit = 140
	}

	a := &DefenseRoomActor{
		roomID:              roomID,
		inviteCode:          inviteCode,
		sharedThemeID:       sharedTheme,
		sharedThemeBy:       sharedThemeBy,
		formationVfxID:      strings.TrimSpace(req.FormationVfxID),
		puzzleID:            strings.TrimSpace(req.PuzzleID),
		puzzleTitle:         strings.TrimSpace(req.PuzzleTitle),
		isPuzzleVerify:      req.IsPuzzleVerify,
		puzzleStartSpirit:   puzStartSpirit,
		inbox:               make(chan roomMsg, 256),
		stopped:             make(chan struct{}),
		tickMs:              tickMs,
		cityNodeURL:         strings.TrimRight(strings.TrimSpace(cityNodeURL), "/"),
		tokens:              tokens,
		httpClient:          &http.Client{Timeout: 4 * time.Second},
		mode:                mode,
		roomAffix:           affixID,
		roomAffixLabel:      affixLabel,
		weeklyAffix:         weeklyAffix,
		openBackfill:        openBackfill,
		defenderFormation:   defForm.ID,
		attackerFormation:   "tianfu",
		dizaiOpeningGranted: dizaiGranted,
		coreShield:          initCoreShield,
		banWindowMs:         banWindowMs,
		bannedSkills:        make(map[string]bool),
		teamBanned:          make(map[string]bool),
		telegraphCooldownMs: 4500,
		cityID:              req.CityID,
		cityName:            req.CityName,
		hostPlayerID:        hostID,
		hostName:            hostName,
		gridW:               w,
		gridH:               h,
		powerBonus:          powerBonus,
		waterBonus:          waterBonus,
		synergy:             syn,
		synergySummary:      synTags,
		status:              "running",
		currentWave:         0,
		maxWaves:            maxWaves,
		remainMs:            remainMs,
		cityHP:              maxHP,
		maxCityHP:           maxHP,
		blessingRerollsLeft: rerolls,
		blessingSeed:        time.Now().UnixNano()%100000 + 17,
		activeBlessings:     make(map[string]bool),
		roadPath:            append([]domain.GridCoord(nil), road...),
		landmarks:           landmarks,
		players:             make(map[string]*domain.DefensePlayer),
		sessions:            make(map[string]*Session),
		towers:              make(map[string]*towerRuntime),
		towerAt:             make(map[[2]int]string),
		enemies:             make(map[string]*enemyRuntime),
		waveCooldownMs:      1200,
	}
	if a.cityName == "" {
		a.cityName = "云间仙城"
	}
	go a.loop()
	return a
}

func (a *DefenseRoomActor) send(msg roomMsg) bool {
	select {
	case a.inbox <- msg:
		return true
	case <-a.stopped:
		return false
	}
}

func (a *DefenseRoomActor) Join(s *Session) { a.send(mJoin{session: s}) }

func (a *DefenseRoomActor) Leave(sessionID string) {
	done := make(chan struct{})
	if a.send(mLeave{sessionID: sessionID, done: done}) {
		select {
		case <-done:
		case <-a.stopped:
		}
	}
}

func (a *DefenseRoomActor) PlaceTower(s *Session, req domain.PlaceTowerPayload) {
	a.send(mPlaceTower{session: s, req: req})
}

func (a *DefenseRoomActor) CastSkill(s *Session, req domain.CastSkillPayload) {
	a.send(mCastSkill{session: s, req: req})
}

func (a *DefenseRoomActor) DispatchAssault(s *Session, req domain.DispatchAssaultPayload) {
	a.send(mDispatchAssault{session: s, req: req})
}

func (a *DefenseRoomActor) SwitchTeam(s *Session, team string) {
	a.send(mSwitchTeam{session: s, team: team})
}

func (a *DefenseRoomActor) ChooseBlessing(s *Session, blessingID string) {
	a.send(mChooseBlessing{session: s, blessingID: blessingID})
}

func (a *DefenseRoomActor) RerollBlessing(s *Session) {
	a.send(mRerollBlessing{session: s})
}

func (a *DefenseRoomActor) SkipBlessing(s *Session) {
	a.send(mSkipBlessing{session: s})
}

func (a *DefenseRoomActor) QuickEmote(s *Session, emoteID string) {
	a.send(mQuickEmote{session: s, emoteID: emoteID})
}

func (a *DefenseRoomActor) WithdrawEndless(s *Session) {
	a.send(mWithdrawEndless{session: s})
}

func (a *DefenseRoomActor) SelectFormation(s *Session, formationID string) {
	a.send(mSelectFormation{session: s, formationID: formationID})
}

func (a *DefenseRoomActor) BanSkill(s *Session, skillID string) {
	a.send(mBanSkill{session: s, skillID: skillID})
}

func (a *DefenseRoomActor) Surrender(s *Session) {
	a.send(mSurrender{session: s})
}

func (a *DefenseRoomActor) StartMatch(s *Session) {
	a.send(mStartMatch{session: s})
}

// StepTicks 供自动化测试确定性推进 N 个固定模拟步长
func (a *DefenseRoomActor) StepTicks(steps int) {
	done := make(chan struct{})
	if a.send(mStepTicks{steps: steps, done: done}) {
		select {
		case <-done:
		case <-a.stopped:
		}
	}
}

func (a *DefenseRoomActor) Summary() domain.DefenseRoomSummary {
	ch := make(chan domain.DefenseRoomSummary, 1)
	if !a.send(mSummary{reply: ch}) {
		return domain.DefenseRoomSummary{RoomID: a.roomID}
	}
	select {
	case v := <-ch:
		return v
	case <-a.stopped:
		return domain.DefenseRoomSummary{RoomID: a.roomID}
	}
}

func (a *DefenseRoomActor) Snapshot() domain.BattleStateSnapshot {
	ch := make(chan domain.BattleStateSnapshot, 1)
	if !a.send(mSnapshot{reply: ch}) {
		return domain.BattleStateSnapshot{RoomID: a.roomID}
	}
	select {
	case v := <-ch:
		return v
	case <-a.stopped:
		return domain.BattleStateSnapshot{RoomID: a.roomID}
	}
}

func (a *DefenseRoomActor) Stop() {
	a.stopOnce.Do(func() {
		done := make(chan struct{})
		select {
		case a.inbox <- mStop{done: done}:
			<-done
		case <-a.stopped:
		}
	})
}

func (a *DefenseRoomActor) CanEvict(nowUnix, ttlSeconds int64) bool {
	fin := a.finishedAtUnix.Load()
	return fin > 0 && nowUnix-fin >= ttlSeconds && a.activeSessions.Load() == 0
}

func (a *DefenseRoomActor) loop() {
	defer close(a.stopped)
	ticker := time.NewTicker(time.Duration(a.tickMs) * time.Millisecond)
	defer ticker.Stop()
	var tickerCh <-chan time.Time = ticker.C

	syncLifecycle := func() {
		a.activeSessions.Store(int32(len(a.sessions)))
		if a.status == "finished" && tickerCh != nil {
			ticker.Stop()
			tickerCh = nil
		}
	}

	for {
		select {
		case raw := <-a.inbox:
			switch m := raw.(type) {
			case mJoin:
				a.handleJoin(m.session)
			case mLeave:
				a.handleLeave(m.sessionID)
				if m.done != nil {
					close(m.done)
				}
			case mPlaceTower:
				a.handlePlaceTower(m.session, m.req)
			case mCastSkill:
				a.handleCastSkill(m.session, m.req)
			case mDispatchAssault:
				a.handleDispatchAssault(m.session, m.req)
			case mSwitchTeam:
				a.handleSwitchTeam(m.session, m.team)
			case mChooseBlessing:
				a.handleChooseBlessing(m.session, m.blessingID)
			case mRerollBlessing:
				a.handleRerollBlessing(m.session)
			case mSkipBlessing:
				a.handleSkipBlessing(m.session)
			case mQuickEmote:
				a.handleQuickEmote(m.session, m.emoteID)
			case mWithdrawEndless:
				if a.mode == "endless_wave" && a.status == "running" {
					a.finishMatch(true, "defender")
				}
			case mSelectFormation:
				a.handleSelectFormation(m.session, m.formationID)
			case mBanSkill:
				a.handleBanSkill(m.session, m.skillID)
			case mSurrender:
				a.handleSurrender(m.session)
			case mStartMatch:
				if a.status == "waiting" {
					a.status = "running"
					a.broadcastState()
				}
			case mStepTicks:
				for i := 0; i < m.steps; i++ {
					a.stepSim(a.tickMs)
				}
				a.broadcastState()
				close(m.done)
			case mSummary:
				m.reply <- a.buildSummary()
			case mSnapshot:
				m.reply <- a.buildSnapshot()
			case mStop:
				close(m.done)
				return
			}
			syncLifecycle()
		case <-tickerCh:
			if len(a.sessions) > 0 && a.status == "running" {
				a.stepSim(a.tickMs)
				a.broadcastAccMs += a.tickMs
				if a.broadcastAccMs >= 200 {
					a.broadcastAccMs = 0
					a.broadcastState()
				}
			}
			syncLifecycle()
		}
	}
}

func (a *DefenseRoomActor) handleJoin(s *Session) {
	team := strings.ToLower(strings.TrimSpace(s.Team))
	if a.mode != "pvp_duel" {
		team = "defender"
	} else if team != "attacker" && team != "defender" {
		// PvP 演武：房主默认守方，首位非房主加入默认攻方，随时可切阵营
		if s.PlayerID == a.hostPlayerID {
			team = "defender"
		} else {
			team = "attacker"
		}
	}
	s.Team = team
	a.sessions[s.SessionID] = s

	// 多人联机社交视觉裂变：房内任意一名队友拥有并开启节庆主题皮肤，全队立即免费共享视觉氛围（0 数值加成）
	st := strings.TrimSpace(s.SharedThemeID)
	if st != "" && st != "theme_classic" && (a.sharedThemeID == "" || a.sharedThemeID == "theme_classic") {
		a.sharedThemeID = st
		a.sharedThemeBy = s.Nickname
	}

	if _, exists := a.players[s.PlayerID]; !exists {
		initSpirit := 140 + a.powerBonus/2 + a.synergy.StartSpiritBonus
		if a.mode == "puzzle_challenge" {
			initSpirit = a.puzzleStartSpirit
		} else if team == "attacker" {
			initSpirit = 120
		}
		a.players[s.PlayerID] = &domain.DefensePlayer{
			PlayerID:    s.PlayerID,
			Nickname:    s.Nickname,
			AvatarID:    s.AvatarID,
			Team:        team,
			Spirit:      initSpirit,
			IsCommander: s.PlayerID == a.hostPlayerID || len(a.players) == 0,
		}
	} else {
		a.players[s.PlayerID].Team = team
		a.players[s.PlayerID].Nickname = s.Nickname
		a.players[s.PlayerID].AvatarID = s.AvatarID
	}

	a.sendTo(s, "battle_state", a.buildSnapshot())
	a.broadcastState()
	log.Printf("defense_actor room_id=%s mode=%s event=player_joined player_id=%s team=%s", a.roomID, a.mode, s.PlayerID, team)
}

func (a *DefenseRoomActor) handleLeave(sessionID string) {
	s, ok := a.sessions[sessionID]
	if !ok {
		return
	}
	delete(a.sessions, sessionID)
	a.broadcastState()
	log.Printf("defense_actor room_id=%s event=player_left player_id=%s", a.roomID, s.PlayerID)
}

func (a *DefenseRoomActor) handleSwitchTeam(s *Session, team string) {
	if a.mode != "pvp_duel" {
		return
	}
	t := strings.ToLower(strings.TrimSpace(team))
	if t != "defender" && t != "attacker" {
		return
	}
	s.Team = t
	if p, ok := a.players[s.PlayerID]; ok {
		p.Team = t
	}
	a.broadcastState()
}

func (a *DefenseRoomActor) handlePlaceTower(s *Session, req domain.PlaceTowerPayload) {
	if a.status != "running" {
		a.sendError(s, "MATCH_NOT_RUNNING", "战局已结束")
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "defender" {
		a.sendError(s, "DEFENDER_ONLY", "仅守城阵营可布置防御阵眼")
		return
	}
	spec, ok := sim.TowerCatalog[strings.ToLower(strings.TrimSpace(req.Kind))]
	if !ok {
		a.sendError(s, "INVALID_TOWER", "未知防御阵塔类型")
		return
	}
	if req.X < 0 || req.Y < 0 || req.X >= a.gridW || req.Y >= a.gridH {
		a.sendError(s, "OUT_OF_BOUNDS", "阵眼坐标越界")
		return
	}
	coord := [2]int{req.X, req.Y}
	if existingID, occ := a.towerAt[coord]; occ {
		tr := a.towers[existingID]
		if tr != nil && tr.data.Level < 3 {
			upCost := spec.Cost
			if p.Spirit < upCost {
				a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("升级阵眼需 %d 灵力", upCost))
				return
			}
			p.Spirit -= upCost
			a.totalSpiritSpent += upCost
			tr.data.Level++
			p.Score += 15
			a.broadcastState()
			return
		}
		a.sendError(s, "OCCUPIED", "该格已有满级防御阵眼")
		return
	}
	if p.Spirit < spec.Cost {
		a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("布置阵眼需 %d 灵力，当前 %d", spec.Cost, p.Spirit))
		return
	}
	p.Spirit -= spec.Cost
	a.totalSpiritSpent += spec.Cost
	a.seq++
	tid := fmt.Sprintf("tw_%s_%d", a.roomID, a.seq)
	resKind := a.resolveTowerResonance(spec.Kind, req.X, req.Y)
	a.towers[tid] = &towerRuntime{
		data: domain.DefenseTower{
			TowerID:       tid,
			Kind:          spec.Kind,
			X:             req.X,
			Y:             req.Y,
			Level:         1,
			OwnerID:       p.PlayerID,
			OwnerName:     p.Nickname,
			ResonanceKind: resKind,
		},
	}
	a.towerAt[coord] = tid
	p.Score += 10
	a.broadcastState()
}

func (a *DefenseRoomActor) handleSelectFormation(s *Session, formationID string) {
	if a.status != "running" {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil {
		return
	}
	// 协同/无尽/瑞兽前 2 波可免费切阵，PvP 演武开局 15 秒准备窗内免费切阵
	if a.mode == "pvp_duel" && a.banWindowMs <= 0 {
		a.sendError(s, "FORMATION_LOCKED", "演武准备期已结束，本局阵法已锁定")
		return
	}
	if a.mode != "pvp_duel" && a.currentWave > 2 {
		a.sendError(s, "FORMATION_LOCKED", "第 2 波后阵法已定型，无法再切换")
		return
	}
	spec := sim.NormalizeFormation(formationID)
	if p.Team == "attacker" {
		a.attackerFormation = spec.ID
	} else {
		a.defenderFormation = spec.ID
		if spec.ID == "dizai" && !a.dizaiOpeningGranted {
			a.coreShield += 40
			a.dizaiOpeningGranted = true
		}
	}
	a.broadcastState()
}

func (a *DefenseRoomActor) handleBanSkill(s *Session, skillID string) {
	if a.status != "running" || a.mode != "pvp_duel" {
		return
	}
	if a.banWindowMs <= 0 {
		a.sendError(s, "BAN_WINDOW_CLOSED", "开局 15 秒同步暗 Ban 窗口已结束")
		return
	}
	p := a.players[s.PlayerID]
	if p == nil {
		return
	}
	if a.teamBanned[p.Team] {
		a.sendError(s, "TEAM_ALREADY_BANNED", "己方本局已使用 1 个禁选位")
		return
	}
	id := strings.ToLower(strings.TrimSpace(skillID))
	if !sim.IsBannablePvpTarget(id) {
		a.sendError(s, "INVALID_BAN_TARGET", "基础三座防御塔永久豁免禁选，仅可禁战术技或重装妖将")
		return
	}
	a.teamBanned[p.Team] = true
	a.bannedSkills[id] = true
	a.broadcastState()
}

func (a *DefenseRoomActor) handleSurrender(s *Session) {
	if a.status != "running" || a.mode != "pvp_duel" {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil {
		return
	}
	if p.Team == "defender" {
		a.finishMatch(false, "attacker")
	} else {
		a.finishMatch(true, "defender")
	}
}

func (a *DefenseRoomActor) handleCastSkill(s *Session, req domain.CastSkillPayload) {
	if a.status != "running" {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "defender" {
		a.sendError(s, "DEFENDER_ONLY", "仅守城阵营可施放护城阵法")
		return
	}
	skill := strings.ToLower(strings.TrimSpace(req.Skill))
	if a.mode == "pvp_duel" && a.bannedSkills[skill] {
		a.sendError(s, "SKILL_BANNED", "该战术技已在本局演武中被封禁")
		return
	}
	costPct := 100
	if a.defenderFormation == "yunchui" {
		costPct -= 20
	}
	if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "water" {
		costPct -= 20
	}
	if costPct < 50 {
		costPct = 50
	}
	calcCost := func(base int) int {
		c := base * costPct / 100
		if c < 10 {
			return 10
		}
		return c
	}

	core := a.roadPath[len(a.roadPath)-1]
	switch skill {
	case "shield":
		cost := calcCost(35)
		if p.Spirit < cost {
			a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("护城结界需 %d 灵力", cost))
			return
		}
		p.Spirit -= cost
		a.totalSpiritSpent += cost
		dur := 6000
		if a.activeBlessings["jade_bastion"] {
			dur += 3000
		}
		a.shieldMs = maxInt(a.shieldMs, dur)
		if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "earth" {
			a.coreShield += 35
		}
		// 瑞兽迎春重踏预警化解：在瑞兽蓄力期间施放护城结界直接成功破招！
		if a.mode == "festival_beast" && a.telegraphRemainMs > 0 {
			a.completeFestivalParry(core)
		}
		p.Score += 20
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "shield", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	case "repair":
		cost := calcCost(40)
		if p.Spirit < cost {
			a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("紧急抢修需 %d 灵力", cost))
			return
		}
		p.Spirit -= cost
		a.totalSpiritSpent += cost
		baseHeal := 55 + a.waterBonus/4
		heal := baseHeal * (100 + a.synergy.RepairBoostPct) / 100
		a.cityHP = clampInt(a.cityHP+heal, 0, a.maxCityHP)
		p.Score += 20
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "repair", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y, Damage: heal})
	case "reinforce":
		if a.reinforceMs > 0 {
			a.sendError(s, "SKILL_ON_COOLDOWN", "灵力驰援增益生效中，结束后方可再次施放")
			return
		}
		cost := calcCost(30)
		if p.Spirit < cost {
			a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("灵力驰援需 %d 灵力", cost))
			return
		}
		p.Spirit -= cost
		a.totalSpiritSpent += cost
		a.reinforceMs = 6000
		// 仅向队友输送 +28 灵力（避免施法者借云垂/水周折扣刷无限灵力），全队获得 6 秒 1.4x 攻速增益
		for _, pl := range a.players {
			if pl.Team == "defender" && pl.PlayerID != p.PlayerID {
				pl.Spirit = clampInt(pl.Spirit+28, 0, 400)
			}
		}
		p.Score += 25
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "reinforce", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	default:
		a.sendError(s, "INVALID_SKILL", "未知守城阵法技能")
		return
	}

	// 木·灵脉涤尘周：施放主动技能返还 12 点灵力
	if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "wood" {
		p.Spirit = clampInt(p.Spirit+12, 0, 400)
	}
	// 水奇策·灵术回响：每第 3 次主动技能免费触发 55% 效果回响
	a.skillCastCount++
	if a.activeBlessings["boon_water_echo"] && a.skillCastCount%3 == 0 {
		switch skill {
		case "shield":
			a.shieldMs += 3300
			a.coreShield += 25
		case "repair":
			a.cityHP = clampInt(a.cityHP+35, 0, a.maxCityHP)
		case "reinforce":
			for _, pl := range a.players {
				if pl.Team == "defender" {
					pl.Spirit = clampInt(pl.Spirit+16, 0, 400)
				}
			}
		}
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "echo", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	}
	a.broadcastState()
}

func (a *DefenseRoomActor) handleDispatchAssault(s *Session, req domain.DispatchAssaultPayload) {
	if a.status != "running" {
		return
	}
	if a.mode != "pvp_duel" {
		a.sendError(s, "PVP_ONLY", "仅城主攻防演武模式可主动派遣攻城妖军")
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "attacker" {
		a.sendError(s, "ATTACKER_ONLY", "仅攻城阵营可调遣妖军进攻")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if a.bannedSkills[kind] {
		a.sendError(s, "UNIT_BANNED", "该攻城妖魔已在本局演武中被封禁")
		return
	}
	spec, ok := sim.EnemyCatalog[kind]
	if !ok || spec.DispatchCost <= 0 {
		a.sendError(s, "INVALID_UNIT", "未知攻城单位")
		return
	}
	cnt := clampInt(req.Count, 1, 3)
	if spec.Kind != "imp" {
		cnt = 1
	}
	cost := spec.DispatchCost * cnt
	if p.Spirit < cost {
		a.sendError(s, "INSUFFICIENT_SPIRIT", fmt.Sprintf("调遣需 %d 妖力，当前 %d", cost, p.Spirit))
		return
	}
	p.Spirit -= cost
	for i := 0; i < cnt; i++ {
		a.pendingSpawns = append(a.pendingSpawns, spec.Kind)
	}
	p.Score += 12 * cnt
	a.broadcastState()
}

func (a *DefenseRoomActor) handleChooseBlessing(s *Session, blessingID string) {
	if a.status != "running" || a.mode == "pvp_duel" || len(a.pendingBlessings) == 0 {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "defender" {
		return
	}
	id := strings.TrimSpace(blessingID)
	found := false
	for _, opt := range a.pendingBlessings {
		if opt.BlessingID == id {
			found = true
			break
		}
	}
	if !found {
		a.sendError(s, "INVALID_BLESSING", "该道家祝福不在当前二选一列表中")
		return
	}
	a.activeBlessings[id] = true
	a.pendingBlessings = nil
	switch id {
	case "spirit_spring":
		for _, pl := range a.players {
			if pl.Team == "defender" {
				pl.Spirit = clampInt(pl.Spirit+45, 0, 400)
			}
		}
	case "jade_bastion":
		a.cityHP = clampInt(a.cityHP+55, 0, a.maxCityHP)
	}
	// 选定祝福后立刻缩短波次间隔进入下一波，保持爽快节奏
	if a.waveCooldownMs > 400 {
		a.waveCooldownMs = 400
	}
	p.Score += 15
	a.broadcastState()
}

func (a *DefenseRoomActor) handleRerollBlessing(s *Session) {
	if a.status != "running" || a.mode == "pvp_duel" || len(a.pendingBlessings) == 0 {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "defender" {
		return
	}
	if a.blessingRerollsLeft <= 0 {
		a.sendError(s, "NO_REROLL_LEFT", "本局免费/自愿重随次数已用完")
		return
	}
	a.blessingRerollsLeft--
	a.blessingSeed += 13
	a.offerWaveBlessings()
	a.broadcastState()
}

// handleSkipBlessing 跳过祝福换灵力（补齐「选 / 重随 / 跳过」策略博弈，绝不卡节奏）
func (a *DefenseRoomActor) handleSkipBlessing(s *Session) {
	if a.status != "running" || a.mode == "pvp_duel" || len(a.pendingBlessings) == 0 {
		return
	}
	p := a.players[s.PlayerID]
	if p == nil || p.Team != "defender" {
		return
	}
	a.pendingBlessings = nil
	for _, pl := range a.players {
		if pl.Team == "defender" {
			pl.Spirit = clampInt(pl.Spirit+35, 0, 400)
		}
	}
	if a.waveCooldownMs > 300 {
		a.waveCooldownMs = 300
	}
	a.broadcastState()
}

func (a *DefenseRoomActor) handleQuickEmote(s *Session, emoteID string) {
	labels := map[string]string{
		"fortune":       "招财进宝，岁岁长安！",
		"cheer":         "稳住阵脚，齐心守城！",
		"thunder_water": "水雷联动，天劫退散！",
		"salute":        "拱手纳福，大吉大利！",
	}
	id := strings.ToLower(strings.TrimSpace(emoteID))
	lbl, ok := labels[id]
	if !ok {
		id = "fortune"
		lbl = labels[id]
	}
	a.broadcast("emote_broadcast", domain.QuickEmotePayload{
		SenderID:   s.PlayerID,
		SenderName: s.Nickname,
		AvatarID:   s.AvatarID,
		EmoteID:    id,
		Label:      lbl,
		SentAtUnix: time.Now().Unix(),
	})
}

func (a *DefenseRoomActor) offerWaveBlessings() {
	picks := sim.PickTwoBlessings(a.blessingSeed+int64(a.currentWave*31), a.activeBlessings)
	opts := make([]domain.BlessingOption, 0, len(picks))
	for _, b := range picks {
		opts = append(opts, domain.BlessingOption{
			BlessingID:  b.BlessingID,
			Title:       b.Title,
			Description: b.Description,
		})
	}
	a.pendingBlessings = opts
}

func (a *DefenseRoomActor) stepSim(dtMs int) {
	if a.status != "running" {
		return
	}
	dtSec := float64(dtMs) / 1000.0
	if a.banWindowMs > 0 {
		a.banWindowMs = maxInt(0, a.banWindowMs-dtMs)
	}
	prevShieldMs := a.shieldMs
	if a.shieldMs > 0 {
		a.shieldMs = maxInt(0, a.shieldMs-dtMs)
		if prevShieldMs > 0 && a.shieldMs == 0 && a.activeBlessings["boon_fire_shield_blast"] {
			a.triggerShieldBlast()
		}
	}
	if a.reinforceMs > 0 {
		a.reinforceMs = maxInt(0, a.reinforceMs-dtMs)
	}
	a.remainMs = maxInt(0, a.remainMs-dtMs)

	// 1. 灵力/妖力自然回复（风扬阵额外 +2/s）
	a.spiritRegenAccMs += dtMs
	if a.spiritRegenAccMs >= 1000 {
		a.spiritRegenAccMs -= 1000
		defRegen := 5 + a.powerBonus/25
		if a.activeBlessings["spirit_spring"] {
			defRegen += 2
		}
		if a.defenderFormation == "fengyang" {
			defRegen += 2
		}
		for _, p := range a.players {
			if p.Team == "attacker" {
				p.Spirit = clampInt(p.Spirit+11, 0, 400)
			} else {
				p.Spirit = clampInt(p.Spirit+defRegen, 0, 400)
			}
		}
	}

	// 1.5 木·灵脉涤尘周：石傀/妖将每 5 秒自愈 3%
	if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "wood" && len(a.enemies) > 0 {
		a.woodRegenAccMs += dtMs
		if a.woodRegenAccMs >= 5000 {
			a.woodRegenAccMs -= 5000
			for _, e := range a.enemies {
				if e.data.HP > 0 && e.data.Kind != "imp" {
					heal := maxInt(1, e.data.MaxHP*3/100)
					e.data.HP = clampInt(e.data.HP+heal, 1, e.data.MaxHP)
				}
			}
		}
	}

	// 2. 协同守城 / 无尽守城 / 瑞兽迎春波次推进（借鉴 xuanming 按参战人数动态缩放怪潮，绝不强迫凑满 4 人）
	if a.mode != "pvp_duel" && len(a.pendingSpawns) == 0 && len(a.enemies) == 0 {
		if a.currentWave >= a.maxWaves {
			a.finishMatch(true, "defender")
			return
		}
		if a.currentWave > 0 && a.blessingOfferedWave < a.currentWave {
			a.blessingOfferedWave = a.currentWave
			a.offerWaveBlessings()
			a.waveCooldownMs = 6000
		}
		a.waveCooldownMs -= dtMs
		if a.waveCooldownMs <= 0 {
			a.pendingBlessings = nil
			a.currentWave++
			defCnt := a.activeDefenderCount()
			var plan []sim.WaveSpawn
			if a.mode == "festival_beast" {
				plan = sim.FestivalBeastWavePlan(a.currentWave, defCnt)
			} else {
				plan = sim.ScaledCoopWavePlan(a.currentWave, defCnt)
			}
			for _, sp := range plan {
				for i := 0; i < sp.Count; i++ {
					a.pendingSpawns = append(a.pendingSpawns, sp.Kind)
				}
			}
			a.waveCooldownMs = 2400
		}
	}

	// 3. 按节拍生成待出兵妖魔
	if len(a.pendingSpawns) > 0 {
		a.spawnCooldownMs -= dtMs
		if a.spawnCooldownMs <= 0 {
			kind := a.pendingSpawns[0]
			a.pendingSpawns = a.pendingSpawns[1:]
			a.spawnEnemy(kind)
			a.spawnCooldownMs = 550
		}
	}

	// 4. 防御阵塔寻敌、城建联动、五行阵法、周常五行天象与机制奇策
	speedMult := 1.0
	if a.reinforceMs > 0 {
		speedMult *= 1.4
	}
	if a.defenderFormation == "fengyang" {
		speedMult *= 1.2
	}
	pvpDefCounterPct := 0
	if a.mode == "pvp_duel" {
		pvpDefCounterPct = sim.FormationCounterPct(a.defenderFormation, a.attackerFormation)
	}
	for _, tr := range a.towers {
		if tr.cooldownMs > 0 {
			tr.cooldownMs -= int(float64(dtMs) * speedMult)
			if tr.cooldownMs > 0 {
				continue
			}
		}
		spec := sim.TowerCatalog[tr.data.Kind]
		rng := spec.Range
		if tr.data.Kind == "thunder" && a.defenderFormation == "tianfu" {
			rng += 0.5
		}
		if tr.data.ResonanceKind == "civic" && tr.data.Kind == "fire" {
			rng += 0.6
		}
		target := a.findTargetInRange(float64(tr.data.X), float64(tr.data.Y), rng)
		if target == nil {
			continue
		}
		dmg := int(float64(spec.Damage) * (1.0 + 0.35*float64(tr.data.Level-1)))
		if tr.data.Kind == "thunder" {
			if tr.data.ResonanceKind == "power" {
				dmg = dmg * 120 / 100
			}
			if a.defenderFormation == "tianfu" {
				dmg = dmg * 115 / 100
			}
			if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "metal" {
				dmg = dmg * 115 / 100
			}
		}
		if tr.data.Kind == "fire" {
			if tr.data.ResonanceKind == "civic" {
				dmg = dmg * 115 / 100
			}
			if a.activeBlessings["fire_blazing"] {
				dmg = dmg * 130 / 100
			}
			if a.defenderFormation == "huyi" {
				dmg = dmg * 125 / 100
			}
			if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "fire" {
				dmg = dmg * 120 / 100
			}
		}
		if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "earth" && a.shieldMs > 0 {
			dmg = dmg * 110 / 100
		}
		if pvpDefCounterPct > 0 {
			dmg = dmg * (100 + pvpDefCounterPct) / 100
		}
		cdMs := spec.CooldownMs
		if tr.data.Kind == "thunder" && a.synergy.ThunderHastePct > 0 {
			cdMs = maxInt(320, cdMs*(100-a.synergy.ThunderHastePct)/100)
		}
		tr.cooldownMs = cdMs

		slowMs := spec.SlowMs
		splashRad := spec.SplashRad
		if tr.data.Kind == "water" {
			if tr.data.ResonanceKind == "water" {
				slowMs = slowMs * 135 / 100
				splashRad += 0.4
			}
			if a.synergy.WaterSlowPct > 0 {
				slowMs = slowMs * (100 + a.synergy.WaterSlowPct) / 100
			}
			if a.defenderFormation == "yunchui" {
				slowMs = slowMs * 135 / 100
			}
			if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "water" {
				slowMs = slowMs * 125 / 100
			}
			if a.activeBlessings["water_frost"] {
				slowMs = slowMs * 140 / 100
				splashRad += 0.5
			}
		}

		effectKind := tr.data.Kind
		reportedDmg := dmg
		if tr.data.Kind == "thunder" && target.data.Slowed {
			// 水雷感电联动：寒水减速状态遭遇雷霆阵塔触发额外感电落雷爆伤！
			bonusPct := 135
			if a.activeBlessings["thunder_chain"] {
				bonusPct = 160
			}
			if a.roomAffix == "thunder_storm" {
				bonusPct += 25
			}
			dmg = dmg * bonusPct / 100
			reportedDmg = dmg
			effectKind = "combo_shock"
			a.comboCount++
		}

		if splashRad > 0 {
			triggeredScorch := false
			for _, e := range a.enemies {
				if dist2D(e.data.X, e.data.Y, target.data.X, target.data.Y) <= splashRad {
					hitDmg := dmg
					if tr.data.Kind == "fire" && e.data.Slowed {
						scorchPct := 125
						if a.activeBlessings["fire_blazing"] {
							scorchPct = 140
						}
						if a.defenderFormation == "huyi" {
							scorchPct += 15
						}
						hitDmg = hitDmg * scorchPct / 100
						triggeredScorch = true
					}
					a.damageEnemy(e, hitDmg, slowMs, tr.data.OwnerID)
				}
			}
			if triggeredScorch {
				effectKind = "combo_scorch"
				reportedDmg = dmg * 125 / 100
				a.comboCount++
			}
		} else {
			a.damageEnemy(target, dmg, slowMs, tr.data.OwnerID)
			// 金奇策·暴击溅射：雷霆阵塔命中时向 3 格内另一名存活妖魔溅射 40% 真伤
			if tr.data.Kind == "thunder" && a.activeBlessings["boon_metal_splash"] {
				splashDmg := maxInt(1, dmg*40/100)
				for _, other := range a.enemies {
					if other.data.EnemyID != target.data.EnemyID && other.data.HP > 0 && dist2D(other.data.X, other.data.Y, target.data.X, target.data.Y) <= 3.0 {
						a.damageEnemy(other, splashDmg, 0, tr.data.OwnerID)
						break
					}
				}
			}
		}

		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{
			Kind:   effectKind,
			FromX:  float64(tr.data.X),
			FromY:  float64(tr.data.Y),
			ToX:    target.data.X,
			ToY:    target.data.Y,
			Damage: reportedDmg,
		})
	}

	// 4.5 瑞兽迎春重踏预警与化解判定
	if a.mode == "festival_beast" {
		a.stepFestivalTelegraph(dtMs)
	}

	// 5. 推进敌军沿城内道路向城防核心行进
	for id, e := range a.enemies {
		if e.data.HP <= 0 {
			delete(a.enemies, id)
			continue
		}
		if e.slowRemainMs > 0 {
			e.slowRemainMs = maxInt(0, e.slowRemainMs-dtMs)
			e.data.Slowed = e.slowRemainMs > 0
		}
		spd := e.spec.SpeedTilesPs
		if a.roomAffix == "thunder_storm" {
			spd *= 1.15
		}
		if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "water" {
			spd *= 1.08
		}
		if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "fire" && (e.data.Kind == "boss" || e.data.Kind == "nian_boss") && e.data.HP*100 <= e.data.MaxHP*60 {
			spd *= 1.18
		}
		if e.data.Slowed {
			spd *= 0.55
		}
		a.advanceEnemyAlongPath(e, spd*dtSec)
		if e.data.PathIndex >= len(a.roadPath)-1 {
			delete(a.enemies, id)
			if a.applyCoreDamage(e.spec.CoreDamage) {
				a.finishMatch(false, "attacker")
				return
			}
		}
	}

	// 6. PvP 演武倒计时结束：守方城防未破则守方胜
	if a.mode == "pvp_duel" && a.remainMs <= 0 {
		a.finishMatch(true, "defender")
		return
	}
	// 协同守城 / 瑞兽迎春 / 千城演阵坊考题击退全部波次胜利判定
	if (a.mode == "coop_wave" || a.mode == "festival_beast" || a.mode == "puzzle_challenge") && a.currentWave >= a.maxWaves && len(a.pendingSpawns) == 0 && len(a.enemies) == 0 {
		a.finishMatch(true, "defender")
		return
	}
}

// resolveTowerResonance 检查新建防御阵塔是否位于真实城建阵眼（电厂/水厂/地标）2.5 格内并触发实体共鸣（PvP 自动关闭）
func (a *DefenseRoomActor) resolveTowerResonance(towerKind string, tx, ty int) string {
	if a.mode == "pvp_duel" || len(a.landmarks) == 0 {
		return ""
	}
	want := ""
	switch towerKind {
	case "thunder":
		want = "power"
	case "water":
		want = "water"
	case "fire":
		want = "civic"
	default:
		return ""
	}
	for _, lm := range a.landmarks {
		if lm.Kind == want && dist2D(float64(tx), float64(ty), float64(lm.X), float64(lm.Y)) <= 2.5 {
			return want
		}
	}
	return ""
}

func (a *DefenseRoomActor) activeDefenderCount() int {
	cnt := 0
	for _, s := range a.sessions {
		if s.Team != "attacker" {
			cnt++
		}
	}
	if cnt < 1 {
		cnt = 1
	}
	return cnt
}

// applyCoreDamage 统一结算城防受击（阵法减伤 / 结界减半 / 玄玉盾吸收 / 火奇策破盾反炸 / 土奇策危急玄盾）
func (a *DefenseRoomActor) applyCoreDamage(rawDmg int) bool {
	dmg := rawDmg
	if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "earth" {
		dmg = dmg * 110 / 100
	}
	if a.mode == "pvp_duel" && sim.FormationCounterPct(a.attackerFormation, a.defenderFormation) > 0 {
		dmg = dmg * 105 / 100
	}
	if a.defenderFormation == "dizai" {
		dmg = maxInt(1, dmg*90/100)
	}
	if a.shieldMs > 0 {
		dmg = maxInt(1, dmg/2)
	}
	if a.coreShield > 0 {
		if a.coreShield >= dmg {
			a.coreShield -= dmg
			dmg = 0
		} else {
			dmg -= a.coreShield
			a.coreShield = 0
		}
		if a.coreShield == 0 && a.activeBlessings["boon_fire_shield_blast"] {
			a.triggerShieldBlast()
		}
	}
	a.cityHP = maxInt(0, a.cityHP-dmg)
	if a.cityHP > 0 && a.cityHP*100 <= a.maxCityHP*35 && a.activeBlessings["boon_earth_clutch_shield"] && !a.clutchShieldUsed {
		a.clutchShieldUsed = true
		a.coreShield += 60
		a.shieldMs = maxInt(a.shieldMs, 3000)
		core := a.roadPath[len(a.roadPath)-1]
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "shield", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y, Damage: 60})
	}
	return a.cityHP <= 0
}

func (a *DefenseRoomActor) triggerShieldBlast() {
	core := a.roadPath[len(a.roadPath)-1]
	for _, e := range a.enemies {
		if e.data.HP > 0 {
			a.damageEnemy(e, 120, 0, a.hostPlayerID)
		}
	}
	a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "shield_blast", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y, Damage: 120})
}

func (a *DefenseRoomActor) findNianBoss() *enemyRuntime {
	for _, e := range a.enemies {
		if e.data.Kind == "nian_boss" && e.data.HP > 0 {
			return e
		}
	}
	return nil
}

func (a *DefenseRoomActor) stepFestivalTelegraph(dtMs int) {
	boss := a.findNianBoss()
	if boss == nil {
		a.telegraphRemainMs = 0
		a.telegraphText = ""
		a.telegraphDmgAcc = 0
		return
	}
	core := a.roadPath[len(a.roadPath)-1]
	if a.telegraphRemainMs > 0 {
		a.telegraphRemainMs = maxInt(0, a.telegraphRemainMs-dtMs)
		if a.telegraphRemainMs == 0 {
			a.telegraphText = ""
			a.telegraphDmgAcc = 0
			// 未能化解重踏：释放冲击波撞击城防
			if a.applyCoreDamage(28) {
				a.finishMatch(false, "attacker")
			}
			a.telegraphCooldownMs = 6500
		}
		return
	}
	a.telegraphCooldownMs -= dtMs
	if a.telegraphCooldownMs <= 0 {
		a.telegraphRemainMs = 2500
		a.telegraphDmgAcc = 0
		a.telegraphText = "瑞兽蓄力重踏！2.5 秒内开护城结界或集火 180 伤害即可破招回灵！"
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "parry", FromX: boss.data.X, FromY: boss.data.Y, ToX: core.X, ToY: core.Y})
	}
}

func (a *DefenseRoomActor) completeFestivalParry(core domain.GridCoord) {
	a.telegraphRemainMs = 0
	a.telegraphText = ""
	a.telegraphDmgAcc = 0
	a.telegraphCooldownMs = 7000
	a.parryCount++
	for _, pl := range a.players {
		if pl.Team == "defender" {
			pl.Spirit = clampInt(pl.Spirit+30, 0, 400)
			pl.Score += 45
		}
	}
	if boss := a.findNianBoss(); boss != nil {
		boss.slowRemainMs = maxInt(boss.slowRemainMs, 3000)
		boss.data.Slowed = true
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "parry", FromX: core.X, FromY: core.Y, ToX: boss.data.X, ToY: boss.data.Y, Damage: 30})
	}
}

func (a *DefenseRoomActor) spawnEnemy(kind string) {
	spec, ok := sim.EnemyCatalog[kind]
	if !ok {
		return
	}
	scale := 1.0 + 0.14*float64(maxInt(0, a.currentWave-1))
	hp := int(float64(spec.MaxHP) * scale)
	if a.mode != "pvp_duel" && a.weeklyAffix.AffixID == "metal" {
		hp = hp * 110 / 100
	}
	start := a.roadPath[0]
	a.seq++
	eid := fmt.Sprintf("en_%s_%d", a.roomID, a.seq)
	a.enemies[eid] = &enemyRuntime{
		data: domain.DefenseEnemy{
			EnemyID:   eid,
			Kind:      spec.Kind,
			X:         start.X,
			Y:         start.Y,
			HP:        hp,
			MaxHP:     hp,
			PathIndex: 0,
		},
		spec: spec,
	}
}

func (a *DefenseRoomActor) findTargetInRange(tx, ty, rng float64) *enemyRuntime {
	var best *enemyRuntime
	bestProgress := -1.0
	for _, e := range a.enemies {
		if e.data.HP <= 0 {
			continue
		}
		if dist2D(tx, ty, e.data.X, e.data.Y) <= rng {
			prog := float64(e.data.PathIndex) + e.segProgress
			if prog > bestProgress {
				bestProgress = prog
				best = e
			}
		}
	}
	return best
}

func (a *DefenseRoomActor) damageEnemy(e *enemyRuntime, dmg, slowMs int, killerID string) {
	if e.data.HP <= 0 {
		return
	}
	wasSlowed := e.data.Slowed
	e.data.HP -= dmg
	if slowMs > 0 {
		if slowMs > e.slowRemainMs {
			e.slowRemainMs = slowMs
		}
		e.data.Slowed = true
	}
	// 瑞兽迎春：蓄力期间集火打够 180 伤害也可破招！
	if a.mode == "festival_beast" && e.data.Kind == "nian_boss" && a.telegraphRemainMs > 0 {
		a.telegraphDmgAcc += dmg
		if a.telegraphDmgAcc >= 180 {
			a.completeFestivalParry(a.roadPath[len(a.roadPath)-1])
		}
	}
	if e.data.HP <= 0 {
		// 木奇策·寒毒传染：减速目标阵亡时向 2.5 格内周边妖魔传染 2 秒减速
		if wasSlowed && a.activeBlessings["boon_wood_spread"] {
			for _, other := range a.enemies {
				if other.data.EnemyID != e.data.EnemyID && other.data.HP > 0 && dist2D(other.data.X, other.data.Y, e.data.X, e.data.Y) <= 2.5 {
					other.slowRemainMs = maxInt(other.slowRemainMs, 2000)
					other.data.Slowed = true
				}
			}
		}
		a.totalKills++
		gain := e.spec.KillSpirit
		if a.roomAffix == "wealth_rain" {
			gain = gain * 120 / 100
		}
		for _, p := range a.players {
			if p.Team == "defender" {
				p.Spirit = clampInt(p.Spirit+gain, 0, 400)
			}
		}
		if kp, ok := a.players[killerID]; ok {
			kp.Score += e.spec.KillScore
		}
	}
}

func (a *DefenseRoomActor) advanceEnemyAlongPath(e *enemyRuntime, step float64) {
	for step > 0 && e.data.PathIndex < len(a.roadPath)-1 {
		p0 := a.roadPath[e.data.PathIndex]
		p1 := a.roadPath[e.data.PathIndex+1]
		segLen := dist2D(p0.X, p0.Y, p1.X, p1.Y)
		if segLen < 0.001 {
			e.data.PathIndex++
			e.segProgress = 0
			continue
		}
		remDist := segLen * (1.0 - e.segProgress)
		if step >= remDist {
			step -= remDist
			e.data.PathIndex++
			e.segProgress = 0
			e.data.X = p1.X
			e.data.Y = p1.Y
		} else {
			e.segProgress += step / segLen
			e.data.X = p0.X + (p1.X-p0.X)*e.segProgress
			e.data.Y = p0.Y + (p1.Y-p0.Y)*e.segProgress
			step = 0
		}
	}
}

func (a *DefenseRoomActor) finishMatch(defenderVictory bool, winnerTeam string) {
	if a.status == "finished" {
		return
	}
	a.status = "finished"
	a.finishedAtUnix.Store(time.Now().Unix())
	wavesCleared := a.currentWave
	if !defenderVictory && wavesCleared > 0 {
		wavesCleared--
	}
	rewardSilver := int64(800 + a.totalKills*60 + wavesCleared*600)
	rewardHonor := 40 + wavesCleared*25
	if defenderVictory {
		rewardSilver += 2500
		rewardHonor += 80
	}
	if a.activeBlessings["fortune_gold"] {
		rewardSilver = rewardSilver * 120 / 100
		rewardHonor = rewardHonor * 120 / 100
	}
	if a.roomAffix == "wealth_rain" {
		rewardSilver = rewardSilver * 125 / 100
	}
	summary := fmt.Sprintf("城池【%s】护城大阵大捷！击溃 %d 名妖魔，国库获赏 %d 两，荣誉 +%d。", a.cityName, a.totalKills, rewardSilver, rewardHonor)
	if !defenderVictory {
		if a.mode == "pvp_duel" {
			summary = fmt.Sprintf("攻城方攻破【%s】护城防线！演武结束，双方均获实战修缮补给 %d 两。", a.cityName, rewardSilver)
		} else {
			summary = fmt.Sprintf("【%s】防线暂告失守（抵御 %d 波、击溃 %d 名妖魔），已发放灾后修缮补给 %d 两。", a.cityName, wavesCleared, a.totalKills, rewardSilver)
		}
	}

	matchID := fmt.Sprintf("match_%s_%d", a.roomID, time.Now().Unix())
	res := domain.MatchResultEvent{
		MatchID:         matchID,
		RoomID:          a.roomID,
		Mode:            a.mode,
		CityID:          a.cityID,
		DefenderVictory: defenderVictory,
		WinnerTeam:      winnerTeam,
		WavesCleared:    wavesCleared,
		TotalKills:      a.totalKills,
		ParryCount:      a.parryCount,
		RewardSilver:    rewardSilver,
		RewardHonor:     rewardHonor,
		PuzzleID:        a.puzzleID,
		IsPuzzleVerify:  a.isPuzzleVerify,
		SpiritSpent:     a.totalSpiritSpent,
		SummaryText:     summary,
	}
	participants := make([]string, 0, len(a.players))
	for pid := range a.players {
		participants = append(participants, pid)
	}
	a.broadcastState()
	a.broadcast("match_result", res)
	log.Printf("defense_actor room_id=%s mode=%s event=match_finished victory=%t kills=%d silver=%d honor=%d",
		a.roomID, a.mode, defenderVictory, a.totalKills, rewardSilver, rewardHonor)

	if a.cityNodeURL != "" && a.cityID != "" && a.tokens != nil {
		go a.postSettlement(res, participants)
	}
}

func (a *DefenseRoomActor) postSettlement(res domain.MatchResultEvent, participants []string) {
	headline := "护城大阵联防大捷"
	if a.mode == "pvp_duel" {
		headline = "云间城主演武战报"
	} else if a.mode == "puzzle_challenge" && res.DefenderVictory {
		if a.isPuzzleVerify {
			headline = "千城演阵坊验题上架成功"
		} else {
			headline = "千城演阵坊破阵告捷"
		}
	} else if a.mode == "festival_beast" && res.DefenderVictory {
		headline = "瑞兽迎春破阵告捷"
	} else if !res.DefenderVictory {
		headline = "城防天劫修缮通告"
	}
	canonical := fmt.Sprintf("%s|%s|%s|%t|%d|%d|%d", res.MatchID, res.CityID, res.Mode, res.DefenderVictory, res.WavesCleared, res.RewardSilver, res.RewardHonor)
	if a.puzzleID != "" {
		canonical = fmt.Sprintf("%s|%s|%t|%d", canonical, a.puzzleID, a.isPuzzleVerify, a.totalSpiritSpent)
	}
	cb := domain.DefenseSettleCallback{
		MatchID:        res.MatchID,
		CityID:         res.CityID,
		Mode:           res.Mode,
		Victory:        res.DefenderVictory,
		WavesCleared:   res.WavesCleared,
		RewardSilver:   res.RewardSilver,
		RewardHonor:    res.RewardHonor,
		Headline:       headline,
		ParticipantIDs: participants,
		PuzzleID:       a.puzzleID,
		IsPuzzleVerify: a.isPuzzleVerify,
		SpiritSpent:    a.totalSpiritSpent,
		Signature:      a.tokens.SignMessage(canonical),
	}
	raw, err := json.Marshal(cb)
	if err != nil {
		return
	}
	resp, err := a.httpClient.Post(a.cityNodeURL+"/api/v1/internal/defense-settle", "application/json", bytes.NewReader(raw))
	if err != nil {
		log.Printf("defense_actor room_id=%s event=settle_callback_failed err=%v", a.roomID, err)
		return
	}
	_ = resp.Body.Close()
	log.Printf("defense_actor room_id=%s event=settle_callback_ok status=%d", a.roomID, resp.StatusCode)
}

func (a *DefenseRoomActor) buildSummary() domain.DefenseRoomSummary {
	defCnt, atkCnt := 0, 0
	for _, s := range a.sessions {
		if s.Team == "attacker" {
			atkCnt++
		} else {
			defCnt++
		}
	}
	return domain.DefenseRoomSummary{
		RoomID:           a.roomID,
		InviteCode:       a.inviteCode,
		Mode:             a.mode,
		RoomAffix:        a.roomAffix,
		WeeklyAffixID:    a.weeklyAffix.AffixID,
		WeeklyAffixTitle: a.weeklyAffix.Title,
		OpenBackfill:     a.openBackfill,
		CityID:           a.cityID,
		CityName:         a.cityName,
		HostPlayerID:     a.hostPlayerID,
		HostName:         a.hostName,
		SharedThemeID:    a.sharedThemeID,
		SharedThemeBy:    a.sharedThemeBy,
		Status:           a.status,
		CurrentWave:      a.currentWave,
		MaxWaves:         a.maxWaves,
		CityHP:           a.cityHP,
		MaxCityHP:        a.maxCityHP,
		DefenderCount:    defCnt,
		AttackerCount:    atkCnt,
	}
}

func (a *DefenseRoomActor) buildSnapshot() domain.BattleStateSnapshot {
	players := make([]domain.DefensePlayer, 0, len(a.players))
	for _, p := range a.players {
		players = append(players, *p)
	}
	towers := make([]domain.DefenseTower, 0, len(a.towers))
	for _, t := range a.towers {
		towers = append(towers, t.data)
	}
	enemies := make([]domain.DefenseEnemy, 0, len(a.enemies))
	for _, e := range a.enemies {
		enemies = append(enemies, e.data)
	}
	activeBless := make([]string, 0, len(a.activeBlessings))
	for id := range a.activeBlessings {
		activeBless = append(activeBless, id)
	}
	banned := make([]string, 0, len(a.bannedSkills))
	for id := range a.bannedSkills {
		banned = append(banned, id)
	}
	fx := a.pendingEffects
	a.pendingEffects = nil

	return domain.BattleStateSnapshot{
		RoomID:              a.roomID,
		InviteCode:          a.inviteCode,
		Mode:                a.mode,
		RoomAffix:           a.roomAffix,
		RoomAffixLabel:      a.roomAffixLabel,
		WeeklyAffixID:       a.weeklyAffix.AffixID,
		WeeklyAffixTitle:    a.weeklyAffix.Title,
		WeeklyAffixDesc:     a.weeklyAffix.PlayerBoost + " / " + a.weeklyAffix.EnemyTwist,
		OpenBackfill:        a.openBackfill,
		DefenderFormation:   a.defenderFormation,
		AttackerFormation:   a.attackerFormation,
		CoreShield:          a.coreShield,
		BannedSkills:        banned,
		BanWindowSeconds:    (a.banWindowMs + 999) / 1000,
		TelegraphText:       a.telegraphText,
		TelegraphRemainMs:   a.telegraphRemainMs,
		ParryCount:          a.parryCount,
		CityID:              a.cityID,
		CityName:            a.cityName,
		SharedThemeID:       a.sharedThemeID,
		SharedThemeBy:       a.sharedThemeBy,
		FormationVfxID:      a.formationVfxID,
		PuzzleID:            a.puzzleID,
		PuzzleTitle:         a.puzzleTitle,
		IsPuzzleVerify:      a.isPuzzleVerify,
		SpiritSpent:         a.totalSpiritSpent,
		Status:              a.status,
		CurrentWave:         a.currentWave,
		MaxWaves:            a.maxWaves,
		RemainingSeconds:    (a.remainMs + 999) / 1000,
		CityHP:              a.cityHP,
		MaxCityHP:           a.maxCityHP,
		ShieldSeconds:       (a.shieldMs + 999) / 1000,
		ReinforceSeconds:    (a.reinforceMs + 999) / 1000,
		TotalKills:          a.totalKills,
		ComboCount:          a.comboCount,
		BlessingRerollsLeft: a.blessingRerollsLeft,
		PendingBlessings:    append([]domain.BlessingOption(nil), a.pendingBlessings...),
		ActiveBlessings:     activeBless,
		SynergySummary:      append([]string(nil), a.synergySummary...),
		RoadPath:            append([]domain.GridCoord(nil), a.roadPath...),
		Landmarks:           append([]domain.BattleLandmarkNode(nil), a.landmarks...),
		Players:             players,
		Towers:              towers,
		Enemies:             enemies,
		Effects:             fx,
	}
}

func (a *DefenseRoomActor) broadcastState() {
	a.broadcast("battle_state", a.buildSnapshot())
}

func (a *DefenseRoomActor) sendError(s *Session, code, msg string) {
	a.sendTo(s, "error", domain.ErrorPayload{Code: code, Message: msg})
}

func (a *DefenseRoomActor) sendTo(s *Session, msgType string, payload any) {
	frame, err := encodeEnvelope(msgType, a.seq, a.roomID, payload)
	if err != nil {
		return
	}
	select {
	case s.Outbound <- frame:
	default:
	}
}

func (a *DefenseRoomActor) broadcast(msgType string, payload any) {
	frame, err := encodeEnvelope(msgType, a.seq, a.roomID, payload)
	if err != nil {
		return
	}
	for _, s := range a.sessions {
		select {
		case s.Outbound <- frame:
		default:
		}
	}
}

func encodeEnvelope(msgType string, seq int64, roomID string, payload any) (string, error) {
	p, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(domain.DefenseWsEnvelope{
		Type:        msgType,
		Seq:         seq,
		RoomID:      roomID,
		PayloadJSON: string(p),
	})
	return string(raw), err
}

func dist2D(x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	return math.Sqrt(dx*dx + dy*dy)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// DefenseHub 管理本战斗服节点上的全部活跃守城与演武房间 Actor（支持 6 位邀请码 + 一键秒排/补位 + 公平演武匹配）
type DefenseHub struct {
	mu          sync.RWMutex
	rooms       map[string]*DefenseRoomActor
	byCode      map[string]*DefenseRoomActor
	pvpQueue    []*pvpQueueTicket
	pvpMatched  map[string]pvpMatchedResult
	nowFunc     func() time.Time
	tickMs      int
	cityNodeURL string
	tokens      *auth.TokenManager
	seq         int64
}

func NewDefenseHub(tickMs int, cityNodeURL string, tokens *auth.TokenManager) *DefenseHub {
	if tickMs <= 0 {
		tickMs = 100
	}
	return &DefenseHub{
		rooms:       make(map[string]*DefenseRoomActor),
		byCode:      make(map[string]*DefenseRoomActor),
		pvpMatched:  make(map[string]pvpMatchedResult),
		nowFunc:     time.Now,
		tickMs:      tickMs,
		cityNodeURL: cityNodeURL,
		tokens:      tokens,
	}
}

func (h *DefenseHub) SetNowFunc(fn func() time.Time) {
	h.mu.Lock()
	if fn != nil {
		h.nowFunc = fn
	} else {
		h.nowFunc = time.Now
	}
	h.mu.Unlock()
}

func (h *DefenseHub) now() time.Time {
	if h.nowFunc != nil {
		return h.nowFunc()
	}
	return time.Now()
}

func generateInviteCode(seq int64) string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	seed := (time.Now().UnixNano() ^ (seq * 7919)) & 0x7FFFFFFF
	buf := [6]byte{'Y', 'J', 0, 0, 0, 0}
	for i := 2; i < 6; i++ {
		buf[i] = alphabet[seed%int64(len(alphabet))]
		seed = seed/int64(len(alphabet)) + seq*17 + int64(i)*31
	}
	return string(buf[:])
}

const finishedRoomTTLSeconds int64 = 600

func (h *DefenseHub) pruneFinishedRooms() []*DefenseRoomActor {
	nowUnix := h.now().Unix()
	var evicted []*DefenseRoomActor
	h.mu.Lock()
	for id, room := range h.rooms {
		if room.CanEvict(nowUnix, finishedRoomTTLSeconds) {
			delete(h.rooms, id)
			for code, byCodeRoom := range h.byCode {
				if byCodeRoom == room {
					delete(h.byCode, code)
				}
			}
			evicted = append(evicted, room)
		}
	}
	h.mu.Unlock()
	return evicted
}

func (h *DefenseHub) CreateRoom(hostID, hostName string, req domain.CreateDefenseRoomRequest) domain.DefenseRoomSummary {
	for _, r := range h.pruneFinishedRooms() {
		r.Stop()
	}
	h.mu.Lock()
	h.seq++
	rid := fmt.Sprintf("def_%d_%d", time.Now().Unix(), h.seq)
	code := generateInviteCode(h.seq)
	for _, exists := h.byCode[code]; exists; _, exists = h.byCode[code] {
		h.seq++
		code = generateInviteCode(h.seq)
	}
	room := NewDefenseRoomActor(rid, code, hostID, hostName, req, h.tickMs, h.cityNodeURL, h.tokens)
	h.rooms[rid] = room
	h.byCode[code] = room
	h.mu.Unlock()
	return room.Summary()
}

func (h *DefenseHub) Get(roomID string) (*DefenseRoomActor, bool) {
	h.mu.RLock()
	r, ok := h.rooms[roomID]
	if !ok {
		r, ok = h.byCode[strings.ToUpper(strings.TrimSpace(roomID))]
	}
	h.mu.RUnlock()
	return r, ok
}

func (h *DefenseHub) GetByCode(code string) (*DefenseRoomActor, bool) {
	h.mu.RLock()
	r, ok := h.byCode[strings.ToUpper(strings.TrimSpace(code))]
	h.mu.RUnlock()
	return r, ok
}

func (h *DefenseHub) ListSummaries() []domain.DefenseRoomSummary {
	h.mu.RLock()
	list := make([]*DefenseRoomActor, 0, len(h.rooms))
	for _, r := range h.rooms {
		list = append(list, r)
	}
	h.mu.RUnlock()

	out := make([]domain.DefenseRoomSummary, 0, len(list))
	for _, r := range list {
		out = append(out, r.Summary())
	}
	return out
}

func (h *DefenseHub) Shutdown() {
	h.mu.RLock()
	list := make([]*DefenseRoomActor, 0, len(h.rooms))
	for _, r := range h.rooms {
		list = append(list, r)
	}
	h.mu.RUnlock()
	for _, r := range list {
		r.Stop()
	}
}
