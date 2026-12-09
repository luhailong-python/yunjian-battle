package actor

import (
	"fmt"
	"strings"
	"time"

	"defense_node/internal/domain"
	"defense_node/internal/sim"
)

type pvpQueueTicket struct {
	TicketID      string
	PlayerID      string
	Nickname      string
	AvatarID      string
	Rating        int
	FormationID   string
	CityID        string
	CityName      string
	SharedThemeID string
	EnqueuedAt    time.Time
}

type pvpMatchedResult struct {
	Room         domain.DefenseRoomSummary
	AssignedTeam string
	MatchedAt    time.Time
}

// QuickMatch 借鉴 xuanming：
//   - PVE（coop_wave / endless_wave / festival_beast）：优先秒补位进开放野排房，无房则 0 秒建新房立即开战（绝不强迫凑满 4 人）；
//   - PvP（pvp_duel）：按等待时长逐级放宽 Elo 分差（0-10s ±100、10-20s ±200、20s+ 封顶 ±300 硬上限防炸鱼）。
func (h *DefenseHub) QuickMatch(playerID, nickname, avatarID string, req domain.QuickMatchRequest, wsURL string) domain.QuickMatchResponse {
	mode := normalizeMode(req.Mode)
	if mode != "pvp_duel" {
		return h.quickMatchPve(playerID, nickname, req, mode, wsURL)
	}
	return h.quickMatchPvp(playerID, nickname, avatarID, req, wsURL)
}

func (h *DefenseHub) quickMatchPve(playerID, nickname string, req domain.QuickMatchRequest, mode, wsURL string) domain.QuickMatchResponse {
	h.mu.RLock()
	candidates := make([]*DefenseRoomActor, 0, len(h.rooms))
	for _, r := range h.rooms {
		candidates = append(candidates, r)
	}
	h.mu.RUnlock()

	for _, r := range candidates {
		sum := r.Summary()
		if sum.Mode == mode && sum.Status == "running" && sum.OpenBackfill && sum.CurrentWave <= 2 && sum.DefenderCount < 4 {
			return domain.QuickMatchResponse{
				Ok:           true,
				Matched:      true,
				Backfilled:   true,
				Room:         &sum,
				WsURL:        wsURL,
				AssignedTeam: "defender",
				Message:      fmt.Sprintf("已秒速补位加入【%s】协防战局（当前第 %d 波，%d 人在战）！", sum.CityName, sum.CurrentWave, sum.DefenderCount),
			}
		}
	}

	open := true
	createReq := domain.CreateDefenseRoomRequest{
		Mode:          mode,
		FormationID:   req.FormationID,
		OpenBackfill:  &open,
		CityID:        req.CityID,
		CityName:      req.CityName,
		PowerBonus:    req.PowerBonus,
		WaterBonus:    req.WaterBonus,
		Synergy:       req.Synergy,
		SharedThemeID: req.SharedThemeID,
	}
	sum := h.CreateRoom(playerID, nickname, createReq)
	return domain.QuickMatchResponse{
		Ok:           true,
		Matched:      true,
		Backfilled:   false,
		Room:         &sum,
		WsURL:        wsURL,
		AssignedTeam: "defender",
		Message:      fmt.Sprintf("已为你 0 秒开启开放协防战局【%s】（支持路人随时补位，邀请码 %s）！", sum.CityName, sum.InviteCode),
	}
}

func (h *DefenseHub) quickMatchPvp(playerID, nickname, avatarID string, req domain.QuickMatchRequest, wsURL string) domain.QuickMatchResponse {
	now := h.now()
	rating := req.Rating
	if rating <= 0 {
		rating = 1200
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	// 先清理已过期的成局缓存（超过 5 分钟）
	for pid, mr := range h.pvpMatched {
		if now.Sub(mr.MatchedAt) > 5*time.Minute {
			delete(h.pvpMatched, pid)
		}
	}
	if mr, ok := h.pvpMatched[playerID]; ok {
		delete(h.pvpMatched, playerID)
		sum := mr.Room
		return domain.QuickMatchResponse{
			Ok:           true,
			Matched:      true,
			Room:         &sum,
			WsURL:        wsURL,
			AssignedTeam: mr.AssignedTeam,
			Message:      "已匹配到势均力敌的城主对手，立即开战！",
		}
	}

	// 若该玩家已在队列中，直接刷新并返回当前匹配/等待进度
	for i, t := range h.pvpQueue {
		if t.PlayerID == playerID {
			if resp, matched := h.tryPairAtLocked(i, now, wsURL); matched {
				return resp
			}
			waitSec := int(now.Sub(t.EnqueuedAt).Seconds())
			if waitSec < 0 {
				waitSec = 0
			}
			spread := sim.PvpRatingSpreadLimit(waitSec)
			return domain.QuickMatchResponse{
				Ok:            true,
				Matched:       false,
				Queued:        true,
				TicketID:      t.TicketID,
				WaitSeconds:   waitSec,
				CurrentSpread: spread,
				Message:       fmt.Sprintf("正在匹配攻防演武对手（已等 %d 秒，当前分差容差 ±%d，硬上限 ±300）...", waitSec, spread),
			}
		}
	}

	h.seq++
	ticket := &pvpQueueTicket{
		TicketID:      fmt.Sprintf("qm_%d_%d", now.Unix(), h.seq),
		PlayerID:      playerID,
		Nickname:      nickname,
		AvatarID:      avatarID,
		Rating:        rating,
		FormationID:   sim.NormalizeFormation(req.FormationID).ID,
		CityID:        req.CityID,
		CityName:      req.CityName,
		SharedThemeID: req.SharedThemeID,
		EnqueuedAt:    now,
	}
	h.pvpQueue = append(h.pvpQueue, ticket)
	idx := len(h.pvpQueue) - 1
	if resp, matched := h.tryPairAtLocked(idx, now, wsURL); matched {
		return resp
	}
	return domain.QuickMatchResponse{
		Ok:            true,
		Matched:       false,
		Queued:        true,
		TicketID:      ticket.TicketID,
		WaitSeconds:   0,
		CurrentSpread: sim.PvpRatingSpreadLimit(0),
		Message:       "已进入攻防演武公平匹配队列（0-10秒 ±100 分优先，最高 ±300 硬上限防炸鱼）",
	}
}

func (h *DefenseHub) QuickMatchStatus(playerID, wsURL string) domain.QuickMatchResponse {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()

	if mr, ok := h.pvpMatched[playerID]; ok {
		delete(h.pvpMatched, playerID)
		sum := mr.Room
		return domain.QuickMatchResponse{
			Ok:           true,
			Matched:      true,
			Room:         &sum,
			WsURL:        wsURL,
			AssignedTeam: mr.AssignedTeam,
			Message:      "已匹配到演武对手，立即进入战局！",
		}
	}
	for i, t := range h.pvpQueue {
		if t.PlayerID == playerID {
			if resp, matched := h.tryPairAtLocked(i, now, wsURL); matched {
				return resp
			}
			waitSec := int(now.Sub(t.EnqueuedAt).Seconds())
			if waitSec < 0 {
				waitSec = 0
			}
			spread := sim.PvpRatingSpreadLimit(waitSec)
			return domain.QuickMatchResponse{
				Ok:            true,
				Matched:       false,
				Queued:        true,
				TicketID:      t.TicketID,
				WaitSeconds:   waitSec,
				CurrentSpread: spread,
				Message:       fmt.Sprintf("匹配中（已等 %d 秒 · 容差 ±%d）...", waitSec, spread),
			}
		}
	}
	return domain.QuickMatchResponse{
		Ok:      true,
		Matched: false,
		Queued:  false,
		Message: "当前未在匹配队列中",
	}
}

func (h *DefenseHub) CancelQuickMatch(playerID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, t := range h.pvpQueue {
		if t.PlayerID == playerID {
			h.pvpQueue = append(h.pvpQueue[:i], h.pvpQueue[i+1:]...)
			return true
		}
	}
	return false
}

// tryPairAtLocked 在持有 h.mu 时尝试为队列中索引 idx 的票据撮合分差符合逐级放宽上限的最早对手
func (h *DefenseHub) tryPairAtLocked(idx int, now time.Time, wsURL string) (domain.QuickMatchResponse, bool) {
	me := h.pvpQueue[idx]
	myWait := int(now.Sub(me.EnqueuedAt).Seconds())
	if myWait < 0 {
		myWait = 0
	}
	mySpread := sim.PvpRatingSpreadLimit(myWait)

	bestIdx := -1
	bestDiff := 1 << 30
	for j, opp := range h.pvpQueue {
		if j == idx || opp.PlayerID == me.PlayerID {
			continue
		}
		oppWait := int(now.Sub(opp.EnqueuedAt).Seconds())
		if oppWait < 0 {
			oppWait = 0
		}
		oppSpread := sim.PvpRatingSpreadLimit(oppWait)
		// 锚点取两者较长等待者对应的容差曲线（上限恒为 300 防炸鱼），同时保证新入队者不被超硬上限强拉
		allowed := mySpread
		if oppSpread > allowed {
			allowed = oppSpread
		}
		diff := me.Rating - opp.Rating
		if diff < 0 {
			diff = -diff
		}
		if diff <= allowed && diff < bestDiff {
			bestDiff = diff
			bestIdx = j
		}
	}
	if bestIdx < 0 {
		return domain.QuickMatchResponse{}, false
	}

	opp := h.pvpQueue[bestIdx]
	// 按下标降序移除两条票据
	hi, lo := idx, bestIdx
	if lo > hi {
		hi, lo = lo, hi
	}
	h.pvpQueue = append(h.pvpQueue[:hi], h.pvpQueue[hi+1:]...)
	h.pvpQueue = append(h.pvpQueue[:lo], h.pvpQueue[lo+1:]...)

	openFalse := false
	h.seq++
	rid := fmt.Sprintf("def_%d_%d", now.Unix(), h.seq)
	code := generateInviteCode(h.seq)
	for _, exists := h.byCode[code]; exists; _, exists = h.byCode[code] {
		h.seq++
		code = generateInviteCode(h.seq)
	}
	shared := opp.SharedThemeID
	if shared == "" || shared == "theme_classic" {
		shared = me.SharedThemeID
	}
	createReq := domain.CreateDefenseRoomRequest{
		Mode:          "pvp_duel",
		FormationID:   opp.FormationID,
		OpenBackfill:  &openFalse,
		CityID:        opp.CityID,
		CityName:      opp.CityName,
		SharedThemeID: shared,
	}
	room := NewDefenseRoomActor(rid, code, opp.PlayerID, opp.Nickname, createReq, h.tickMs, h.cityNodeURL, h.tokens)
	h.rooms[rid] = room
	h.byCode[code] = room

	sum := room.Summary()
	h.pvpMatched[opp.PlayerID] = pvpMatchedResult{
		Room:         sum,
		AssignedTeam: "defender",
		MatchedAt:    now,
	}
	return domain.QuickMatchResponse{
		Ok:            true,
		Matched:       true,
		Room:          &sum,
		WsURL:         wsURL,
		AssignedTeam:  "attacker",
		CurrentSpread: bestDiff,
		Message:       fmt.Sprintf("公平演武成局！对手【%s】（分差 %d），15秒内可免费切换阵法与同步暗Ban 1项战术技！", opp.Nickname, bestDiff),
	}, true
}

func normalizeMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pvp_duel":
		return "pvp_duel"
	case "endless_wave":
		return "endless_wave"
	case "festival_beast":
		return "festival_beast"
	case "puzzle_challenge":
		return "puzzle_challenge"
	default:
		return "coop_wave"
	}
}
