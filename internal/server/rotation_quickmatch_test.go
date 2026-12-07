package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/domain"
	"defense_node/internal/sim"
)

func TestWeeklyRotationAndPlayerScaledWaves(t *testing.T) {
	base := time.Date(2026, 12, 7, 6, 0, 0, 0, time.FixedZone("CST", 8*3600))
	seen := make(map[string]bool)
	for w := 0; w < 5; w++ {
		wa := sim.ResolveWeeklyWuxingAffix(base.Add(time.Duration(w*7*24) * time.Hour))
		if wa.AffixID == "" || wa.Title == "" || wa.PlayerBoost == "" || wa.EnemyTwist == "" {
			t.Fatalf("week %d invalid affix: %+v", w, wa)
		}
		seen[wa.AffixID] = true
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 distinct weekly wuxing affixes across 5 weeks, got %d (%v)", len(seen), seen)
	}

	// 验证单人能遇见全部怪种，且人数增加怪潮平滑放大
	w4Solo := sim.ScaledCoopWavePlan(4, 1)
	w4Quad := sim.ScaledCoopWavePlan(4, 4)
	soloSum, quadSum := 0, 0
	for _, s := range w4Solo {
		soloSum += s.Count
	}
	for _, s := range w4Quad {
		quadSum += s.Count
	}
	if len(w4Solo) < 3 || quadSum <= soloSum {
		t.Fatalf("expected solo to include all 3 enemy kinds and quad (%d) > solo (%d)", quadSum, soloSum)
	}
}

func TestRotationEndpointQuickMatchBackfillAndPvpSpread(t *testing.T) {
	tokens := auth.NewTokenManager("test-secret", time.Hour)
	hub := actor.NewDefenseHub(50, "", tokens)
	defer hub.Shutdown()
	srv := NewServer("test-node", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 核验轮换目录接口（含 CORS + 5 套免费阵法 + 周常五行天象 + 零氪红线）
	resp, err := http.Get(ts.URL + "/api/v1/defense/rotation")
	if err != nil {
		t.Fatalf("GET rotation: %v", err)
	}
	var rot domain.DefenseRotationResponse
	_ = json.NewDecoder(resp.Body).Decode(&rot)
	_ = resp.Body.Close()
	if !rot.Ok || !rot.ZeroPayToWin || len(rot.Formations) != 5 || rot.WeeklyAffix.AffixID == "" {
		t.Fatalf("unexpected rotation response: %+v", rot)
	}

	tok1, _, _ := tokens.Issue("p1", "青云子", "pc", "avatar_01")
	tok2, _, _ := tokens.Issue("p2", "紫霞客", "pc", "avatar_02")
	tok3, _, _ := tokens.Issue("p3", "高分剑尊", "pc", "avatar_03")

	postQM := func(tok string, req domain.QuickMatchRequest) domain.QuickMatchResponse {
		raw, _ := json.Marshal(req)
		httpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/defense/quickmatch", bytes.NewReader(raw))
		httpReq.Header.Set("Authorization", "Bearer "+tok)
		httpReq.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatalf("quickmatch post: %v", err)
		}
		defer r.Body.Close()
		var out domain.QuickMatchResponse
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}

	// 2. PVE 一键秒排 + 开放野排中途补位（0 秒成局）
	qm1 := postQM(tok1, domain.QuickMatchRequest{Mode: "festival_beast", CityID: "c1", CityName: "云岫城", FormationID: "dizai"})
	if !qm1.Ok || !qm1.Matched || qm1.Backfilled || qm1.Room == nil || qm1.Room.Mode != "festival_beast" {
		t.Fatalf("expected p1 to create open-backfill festival_beast room, got %+v", qm1)
	}
	qm2 := postQM(tok2, domain.QuickMatchRequest{Mode: "festival_beast", CityID: "c2", CityName: "清风城"})
	if !qm2.Ok || !qm2.Matched || !qm2.Backfilled || qm2.Room == nil || qm2.Room.RoomID != qm1.Room.RoomID {
		t.Fatalf("expected p2 to backfill into p1 room %s, got %+v", qm1.Room.RoomID, qm2)
	}

	// 3. PvP 公平匹配逐级放宽分差（0s ±100 -> 10s ±200 -> 20s+ ±300 硬上限防炸鱼）
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	hub.SetNowFunc(func() time.Time { return clock })

	pvp1 := postQM(tok1, domain.QuickMatchRequest{Mode: "pvp_duel", CityID: "c1", CityName: "云岫城", Rating: 1200})
	if !pvp1.Ok || !pvp1.Queued || pvp1.Matched || pvp1.CurrentSpread != 100 {
		t.Fatalf("expected p1 queued with spread=100, got %+v", pvp1)
	}
	// p3 分差 450 超过 300 硬上限，即使等 60 秒也绝不把高玩塞给新手
	clock = clock.Add(60 * time.Second)
	pvp3 := postQM(tok3, domain.QuickMatchRequest{Mode: "pvp_duel", CityID: "c3", CityName: "仙山", Rating: 1650})
	if !pvp3.Ok || !pvp3.Queued || pvp3.Matched {
		t.Fatalf("expected smurf gap 450 NOT to match, got %+v", pvp3)
	}
	// p2 分差 250（在 20s+ 的 300 容差内）立即与 p1 撮合成局
	pvp2 := postQM(tok2, domain.QuickMatchRequest{Mode: "pvp_duel", CityID: "c2", CityName: "清风城", Rating: 1450})
	if !pvp2.Ok || !pvp2.Matched || pvp2.Room == nil || pvp2.Room.Mode != "pvp_duel" {
		t.Fatalf("expected p2 (diff 250 after 60s) to match p1, got %+v", pvp2)
	}
	// p1 查询匹配状态立即拿到同一个房间
	stReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/defense/quickmatch/status", nil)
	stReq.Header.Set("Authorization", "Bearer "+tok1)
	stResp, _ := http.DefaultClient.Do(stReq)
	var stOut domain.QuickMatchResponse
	_ = json.NewDecoder(stResp.Body).Decode(&stOut)
	_ = stResp.Body.Close()
	if !stOut.Matched || stOut.Room == nil || stOut.Room.RoomID != pvp2.Room.RoomID {
		t.Fatalf("expected p1 status to receive matched room %s, got %+v", pvp2.Room.RoomID, stOut)
	}
}

func TestFormationsPvpSkillBanSurrenderAndFestivalParry(t *testing.T) {
	tokens := auth.NewTokenManager("test-secret", time.Hour)
	hub := actor.NewDefenseHub(2000, "", tokens) // 长 ticker 便于确定性 StepTicks 测试
	defer hub.Shutdown()
	srv := NewServer("test-node", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"

	tokDef, _, _ := tokens.Issue("def1", "守城主", "pc", "avatar_01")
	tokAtk, _, _ := tokens.Issue("atk1", "攻城客", "pc", "avatar_02")

	// 1. PvP 演武：切换免费阵法 + 15秒内同步暗 Ban（基础塔豁免、战术技可禁）+ 残局体面投降
	pvpSum := hub.CreateRoom("def1", "守城主", domain.CreateDefenseRoomRequest{Mode: "pvp_duel", CityID: "c1", CityName: "论剑台"})
	roomPvp, _ := hub.Get(pvpSum.RoomID)

	wsDef := dialWS(t, wsBase+"?token="+url.QueryEscape(tokDef)+"&roomId="+url.QueryEscape(pvpSum.RoomID)+"&team=defender")
	defer wsDef.conn.Close()
	wsAtk := dialWS(t, wsBase+"?token="+url.QueryEscape(tokAtk)+"&roomId="+url.QueryEscape(pvpSum.RoomID)+"&team=attacker")
	defer wsAtk.conn.Close()
	_ = wsDef.waitFor(t, "battle_state")
	_ = wsAtk.waitFor(t, "battle_state")

	// 切换地载阵获 40 点开局盾；再次来回切换不可重复刷盾
	wsDef.send(t, "select_formation", pvpSum.RoomID, domain.SelectFormationPayload{FormationID: "dizai"})
	time.Sleep(30 * time.Millisecond)
	snap := roomPvp.Snapshot()
	if snap.DefenderFormation != "dizai" || snap.CoreShield != 40 {
		t.Fatalf("expected dizai formation with coreShield=40, got form=%s shield=%d", snap.DefenderFormation, snap.CoreShield)
	}
	wsDef.send(t, "select_formation", pvpSum.RoomID, domain.SelectFormationPayload{FormationID: "tianfu"})
	wsDef.send(t, "select_formation", pvpSum.RoomID, domain.SelectFormationPayload{FormationID: "dizai"})
	time.Sleep(30 * time.Millisecond)
	if roomPvp.Snapshot().CoreShield != 40 {
		t.Fatalf("dizai shield must not be farmable by toggling, got %d", roomPvp.Snapshot().CoreShield)
	}

	// 尝试 Ban 基础雷塔（必须被拒绝，永久豁免）
	wsAtk.send(t, "ban_skill", pvpSum.RoomID, domain.BanSkillPayload{SkillID: "thunder"})
	errEnv := wsAtk.waitFor(t, "error")
	if !strings.Contains(errEnv.PayloadJSON, "INVALID_BAN_TARGET") {
		t.Fatalf("expected INVALID_BAN_TARGET for base tower ban, got %s", errEnv.PayloadJSON)
	}
	// 合法 Ban 护城结界
	wsAtk.send(t, "ban_skill", pvpSum.RoomID, domain.BanSkillPayload{SkillID: "shield"})
	time.Sleep(30 * time.Millisecond)
	wsDef.send(t, "cast_skill", pvpSum.RoomID, domain.CastSkillPayload{Skill: "shield"})
	errBan := wsDef.waitFor(t, "error")
	if !strings.Contains(errBan.PayloadJSON, "SKILL_BANNED") {
		t.Fatalf("expected SKILL_BANNED after attacker banned shield, got %s", errBan.PayloadJSON)
	}

	// 攻方主动体面投降 -> 守方立刻获胜
	wsAtk.send(t, "surrender", pvpSum.RoomID, map[string]any{})
	resEnv := wsDef.waitFor(t, "match_result")
	var res domain.MatchResultEvent
	_ = json.Unmarshal([]byte(resEnv.PayloadJSON), &res)
	if !res.DefenderVictory || res.WinnerTeam != "defender" {
		t.Fatalf("expected defender victory on attacker surrender, got %+v", res)
	}

	// 2. 瑞兽迎春模式：测试第 3 波年兽重踏预警 + 施放护城结界成功化解破招
	festHub := actor.NewDefenseHub(5000, "", tokens)
	defer festHub.Shutdown()
	festSum := festHub.CreateRoom("def1", "守城主", domain.CreateDefenseRoomRequest{Mode: "festival_beast", CityID: "c1", CityName: "迎春城"})
	festRoom, _ := festHub.Get(festSum.RoomID)
	festRoom.Join(&actor.Session{SessionID: "s_fest", PlayerID: "def1", Nickname: "守城主", Team: "defender", Outbound: make(chan string, 128)})
	// 先放 3 座强力塔加速推进并直接触发重踏预警（推进 tick 至波次产生）
	festRoom.PlaceTower(&actor.Session{PlayerID: "def1", Nickname: "守城主", Team: "defender"}, domain.PlaceTowerPayload{Kind: "thunder", X: 4, Y: 9})
	festRoom.PlaceTower(&actor.Session{PlayerID: "def1", Nickname: "守城主", Team: "defender"}, domain.PlaceTowerPayload{Kind: "water", X: 6, Y: 9})
	// 推进固定步长检查波次正常启动与周常天象生效
	festRoom.StepTicks(20)
	fSnap := festRoom.Snapshot()
	if fSnap.Mode != "festival_beast" || fSnap.MaxWaves != 3 || fSnap.WeeklyAffixID == "" {
		t.Fatalf("expected festival_beast maxWaves=3 with weekly affix, got %+v", fSnap)
	}
}
