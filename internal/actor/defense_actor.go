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
	"time"

	"defense_node/internal/auth"
	"defense_node/internal/domain"
	"defense_node/internal/sim"
)

// Session 表示战斗服房间中的已认证 WebSocket 客户端会话
type Session struct {
	SessionID string
	PlayerID  string
	Nickname  string
	AvatarID  string
	Team      string // defender | attacker
	Outbound  chan string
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
	mode             string // coop_wave | pvp_duel
	cityID           string
	cityName         string
	hostPlayerID     string
	hostName         string
	gridW            int
	gridH            int
	powerBonus       int
	waterBonus       int
	status           string // waiting | running | finished
	currentWave      int
	maxWaves         int
	remainMs         int
	cityHP           int
	maxCityHP        int
	shieldMs         int
	reinforceMs      int
	totalKills       int
	roadPath         []domain.GridCoord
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

func NewDefenseRoomActor(roomID, hostID, hostName string, req domain.CreateDefenseRoomRequest, tickMs int, cityNodeURL string, tokens *auth.TokenManager) *DefenseRoomActor {
	if tickMs <= 0 {
		tickMs = 100
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "pvp_duel" {
		mode = "coop_wave"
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
	road := req.RoadPath
	if len(road) < 2 {
		road = defaultRoadPath(w, h)
	}
	maxHP := 240 + powerBonus + waterBonus
	maxWaves := 5
	remainMs := 180000
	if mode == "pvp_duel" {
		maxWaves = 1
		remainMs = 90000
	}

	a := &DefenseRoomActor{
		roomID:       roomID,
		inbox:        make(chan roomMsg, 256),
		stopped:      make(chan struct{}),
		tickMs:       tickMs,
		cityNodeURL:  strings.TrimRight(strings.TrimSpace(cityNodeURL), "/"),
		tokens:       tokens,
		httpClient:   &http.Client{Timeout: 4 * time.Second},
		mode:         mode,
		cityID:       req.CityID,
		cityName:     req.CityName,
		hostPlayerID: hostID,
		hostName:     hostName,
		gridW:        w,
		gridH:        h,
		powerBonus:   powerBonus,
		waterBonus:   waterBonus,
		status:       "running",
		currentWave:  0,
		maxWaves:     maxWaves,
		remainMs:     remainMs,
		cityHP:       maxHP,
		maxCityHP:    maxHP,
		roadPath:     append([]domain.GridCoord(nil), road...),
		players:      make(map[string]*domain.DefensePlayer),
		sessions:     make(map[string]*Session),
		towers:       make(map[string]*towerRuntime),
		towerAt:      make(map[[2]int]string),
		enemies:      make(map[string]*enemyRuntime),
		waveCooldownMs: 1200,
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

func (a *DefenseRoomActor) loop() {
	defer close(a.stopped)
	ticker := time.NewTicker(time.Duration(a.tickMs) * time.Millisecond)
	defer ticker.Stop()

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
		case <-ticker.C:
			if len(a.sessions) > 0 && a.status == "running" {
				a.stepSim(a.tickMs)
				a.broadcastAccMs += a.tickMs
				if a.broadcastAccMs >= 200 {
					a.broadcastAccMs = 0
					a.broadcastState()
				}
			}
		}
	}
}

func (a *DefenseRoomActor) handleJoin(s *Session) {
	team := strings.ToLower(strings.TrimSpace(s.Team))
	if a.mode == "coop_wave" {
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

	if _, exists := a.players[s.PlayerID]; !exists {
		initSpirit := 140 + a.powerBonus/2
		if team == "attacker" {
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
	a.seq++
	tid := fmt.Sprintf("tw_%s_%d", a.roomID, a.seq)
	a.towers[tid] = &towerRuntime{
		data: domain.DefenseTower{
			TowerID:   tid,
			Kind:      spec.Kind,
			X:         req.X,
			Y:         req.Y,
			Level:     1,
			OwnerID:   p.PlayerID,
			OwnerName: p.Nickname,
		},
	}
	a.towerAt[coord] = tid
	p.Score += 10
	a.broadcastState()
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
	core := a.roadPath[len(a.roadPath)-1]
	switch strings.ToLower(strings.TrimSpace(req.Skill)) {
	case "shield":
		if p.Spirit < 35 {
			a.sendError(s, "INSUFFICIENT_SPIRIT", "护城结界需 35 灵力")
			return
		}
		p.Spirit -= 35
		a.shieldMs = 6000
		p.Score += 20
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "shield", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	case "repair":
		if p.Spirit < 40 {
			a.sendError(s, "INSUFFICIENT_SPIRIT", "紧急抢修需 40 灵力")
			return
		}
		p.Spirit -= 40
		heal := 55 + a.waterBonus/4
		a.cityHP = clampInt(a.cityHP+heal, 0, a.maxCityHP)
		p.Score += 20
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "repair", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	case "reinforce":
		if p.Spirit < 30 {
			a.sendError(s, "INSUFFICIENT_SPIRIT", "灵力驰援需 30 灵力")
			return
		}
		p.Spirit -= 30
		a.reinforceMs = 6000
		for _, pl := range a.players {
			if pl.Team == "defender" {
				pl.Spirit += 28
			}
		}
		p.Score += 25
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{Kind: "reinforce", FromX: core.X, FromY: core.Y, ToX: core.X, ToY: core.Y})
	default:
		a.sendError(s, "INVALID_SKILL", "未知守城阵法技能")
		return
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
	spec, ok := sim.EnemyCatalog[strings.ToLower(strings.TrimSpace(req.Kind))]
	if !ok {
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

func (a *DefenseRoomActor) stepSim(dtMs int) {
	if a.status != "running" {
		return
	}
	dtSec := float64(dtMs) / 1000.0
	if a.shieldMs > 0 {
		a.shieldMs = maxInt(0, a.shieldMs-dtMs)
	}
	if a.reinforceMs > 0 {
		a.reinforceMs = maxInt(0, a.reinforceMs-dtMs)
	}
	a.remainMs = maxInt(0, a.remainMs-dtMs)

	// 1. 灵力/妖力自然回复
	a.spiritRegenAccMs += dtMs
	if a.spiritRegenAccMs >= 1000 {
		a.spiritRegenAccMs -= 1000
		defRegen := 5 + a.powerBonus/25
		for _, p := range a.players {
			if p.Team == "attacker" {
				p.Spirit = clampInt(p.Spirit+11, 0, 400)
			} else {
				p.Spirit = clampInt(p.Spirit+defRegen, 0, 400)
			}
		}
	}

	// 2. 协同守城波次推进
	if a.mode == "coop_wave" && len(a.pendingSpawns) == 0 && len(a.enemies) == 0 {
		if a.currentWave >= a.maxWaves {
			a.finishMatch(true, "defender")
			return
		}
		a.waveCooldownMs -= dtMs
		if a.waveCooldownMs <= 0 {
			a.currentWave++
			for _, sp := range sim.CoopWavePlan(a.currentWave) {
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

	// 4. 防御阵塔寻敌与攻击
	speedMult := 1.0
	if a.reinforceMs > 0 {
		speedMult = 1.4
	}
	for _, tr := range a.towers {
		if tr.cooldownMs > 0 {
			tr.cooldownMs -= int(float64(dtMs) * speedMult)
			if tr.cooldownMs > 0 {
				continue
			}
		}
		spec := sim.TowerCatalog[tr.data.Kind]
		target := a.findTargetInRange(float64(tr.data.X), float64(tr.data.Y), spec.Range)
		if target == nil {
			continue
		}
		dmg := int(float64(spec.Damage) * (1.0 + 0.35*float64(tr.data.Level-1)))
		tr.cooldownMs = spec.CooldownMs
		a.pendingEffects = append(a.pendingEffects, domain.AttackEffect{
			Kind:  tr.data.Kind,
			FromX: float64(tr.data.X),
			FromY: float64(tr.data.Y),
			ToX:   target.data.X,
			ToY:   target.data.Y,
		})
		if spec.SplashRad > 0 {
			for _, e := range a.enemies {
				if dist2D(e.data.X, e.data.Y, target.data.X, target.data.Y) <= spec.SplashRad {
					a.damageEnemy(e, dmg, spec.SlowMs, tr.data.OwnerID)
				}
			}
		} else {
			a.damageEnemy(target, dmg, spec.SlowMs, tr.data.OwnerID)
		}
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
		if e.data.Slowed {
			spd *= 0.55
		}
		a.advanceEnemyAlongPath(e, spd*dtSec)
		if e.data.PathIndex >= len(a.roadPath)-1 {
			dmg := e.spec.CoreDamage
			if a.shieldMs > 0 {
				dmg = maxInt(1, dmg/2)
			}
			a.cityHP = maxInt(0, a.cityHP-dmg)
			delete(a.enemies, id)
			if a.cityHP <= 0 {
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
	// 协同守城击退全部 5 波胜利判定
	if a.mode == "coop_wave" && a.currentWave >= a.maxWaves && len(a.pendingSpawns) == 0 && len(a.enemies) == 0 {
		a.finishMatch(true, "defender")
		return
	}
}

func (a *DefenseRoomActor) spawnEnemy(kind string) {
	spec, ok := sim.EnemyCatalog[kind]
	if !ok {
		return
	}
	scale := 1.0 + 0.14*float64(maxInt(0, a.currentWave-1))
	hp := int(float64(spec.MaxHP) * scale)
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
	e.data.HP -= dmg
	if slowMs > 0 {
		if slowMs > e.slowRemainMs {
			e.slowRemainMs = slowMs
		}
		e.data.Slowed = true
	}
	if e.data.HP <= 0 {
		a.totalKills++
		for _, p := range a.players {
			if p.Team == "defender" {
				p.Spirit = clampInt(p.Spirit+e.spec.KillSpirit, 0, 400)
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
		RewardSilver:    rewardSilver,
		RewardHonor:     rewardHonor,
		SummaryText:     summary,
	}
	a.broadcastState()
	a.broadcast("match_result", res)
	log.Printf("defense_actor room_id=%s mode=%s event=match_finished victory=%t kills=%d silver=%d honor=%d",
		a.roomID, a.mode, defenderVictory, a.totalKills, rewardSilver, rewardHonor)

	if a.cityNodeURL != "" && a.cityID != "" && a.tokens != nil {
		go a.postSettlement(res)
	}
}

func (a *DefenseRoomActor) postSettlement(res domain.MatchResultEvent) {
	headline := "护城大阵联防大捷"
	if a.mode == "pvp_duel" {
		headline = "云间城主演武战报"
	} else if !res.DefenderVictory {
		headline = "城防天劫修缮通告"
	}
	canonical := fmt.Sprintf("%s|%s|%s|%t|%d|%d|%d", res.MatchID, res.CityID, res.Mode, res.DefenderVictory, res.WavesCleared, res.RewardSilver, res.RewardHonor)
	cb := domain.DefenseSettleCallback{
		MatchID:      res.MatchID,
		CityID:       res.CityID,
		Mode:         res.Mode,
		Victory:      res.DefenderVictory,
		WavesCleared: res.WavesCleared,
		RewardSilver: res.RewardSilver,
		RewardHonor:  res.RewardHonor,
		Headline:     headline,
		Signature:    a.tokens.SignMessage(canonical),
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
		RoomID:        a.roomID,
		Mode:          a.mode,
		CityID:        a.cityID,
		CityName:      a.cityName,
		HostPlayerID:  a.hostPlayerID,
		HostName:      a.hostName,
		Status:        a.status,
		CurrentWave:   a.currentWave,
		MaxWaves:      a.maxWaves,
		CityHP:        a.cityHP,
		MaxCityHP:     a.maxCityHP,
		DefenderCount: defCnt,
		AttackerCount: atkCnt,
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
	fx := a.pendingEffects
	a.pendingEffects = nil

	return domain.BattleStateSnapshot{
		RoomID:           a.roomID,
		Mode:             a.mode,
		CityID:           a.cityID,
		CityName:         a.cityName,
		Status:           a.status,
		CurrentWave:      a.currentWave,
		MaxWaves:         a.maxWaves,
		RemainingSeconds: (a.remainMs + 999) / 1000,
		CityHP:           a.cityHP,
		MaxCityHP:        a.maxCityHP,
		ShieldSeconds:    (a.shieldMs + 999) / 1000,
		ReinforceSeconds: (a.reinforceMs + 999) / 1000,
		TotalKills:       a.totalKills,
		RoadPath:         append([]domain.GridCoord(nil), a.roadPath...),
		Players:          players,
		Towers:           towers,
		Enemies:          enemies,
		Effects:          fx,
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

// DefenseHub 管理本战斗服节点上的全部活跃守城与演武房间 Actor
type DefenseHub struct {
	mu          sync.RWMutex
	rooms       map[string]*DefenseRoomActor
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
		tickMs:      tickMs,
		cityNodeURL: cityNodeURL,
		tokens:      tokens,
	}
}

func (h *DefenseHub) CreateRoom(hostID, hostName string, req domain.CreateDefenseRoomRequest) domain.DefenseRoomSummary {
	h.mu.Lock()
	h.seq++
	rid := fmt.Sprintf("def_%d_%d", time.Now().Unix(), h.seq)
	room := NewDefenseRoomActor(rid, hostID, hostName, req, h.tickMs, h.cityNodeURL, h.tokens)
	h.rooms[rid] = room
	h.mu.Unlock()
	return room.Summary()
}

func (h *DefenseHub) Get(roomID string) (*DefenseRoomActor, bool) {
	h.mu.RLock()
	r, ok := h.rooms[roomID]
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
