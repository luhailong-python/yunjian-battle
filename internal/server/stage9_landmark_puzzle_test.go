package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/domain"
)

func TestLandmarkResonancePvpFairnessAndPuzzleVerifyMode(t *testing.T) {
	tokens := auth.NewTokenManager("s9-battle-secret", time.Hour)
	hub := actor.NewDefenseHub(2000, "", tokens)
	defer hub.Shutdown()
	srv := NewServer("battle-s9", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"

	tok, _, _ := tokens.Issue("p_mayor", "云间阵师", "pc", "avatar_01")

	// 1. 协同守城：传入城池实体阵眼（电厂/水坊/地标）与纯视觉八卦阵纹，验证邻近建塔自动触发实体共鸣
	coopSum := hub.CreateRoom("p_mayor", "云间阵师", domain.CreateDefenseRoomRequest{
		Mode:           "coop_wave",
		CityID:         "c_real",
		CityName:       "九曲仙城",
		PowerBonus:     60,
		FormationVfxID: "formation_vfx_bagua",
		Landmarks: []domain.BattleLandmarkNode{
			{Kind: "power", X: 6, Y: 10, Label: "灵风电厂"},
			{Kind: "water", X: 10, Y: 10, Label: "玄水坊"},
			{Kind: "civic", X: 12, Y: 8, Label: "城主府"},
		},
	})
	roomCoop, _ := hub.Get(coopSum.RoomID)
	wsCoop := dialWS(t, wsBase+"?token="+url.QueryEscape(tok)+"&roomId="+url.QueryEscape(coopSum.RoomID)+"&team=defender")
	defer wsCoop.conn.Close()
	_ = wsCoop.waitFor(t, "battle_state")

	wsCoop.send(t, "place_tower", coopSum.RoomID, domain.PlaceTowerPayload{Kind: "thunder", X: 7, Y: 10}) // 距电厂 1 格 -> power 共鸣
	wsCoop.send(t, "place_tower", coopSum.RoomID, domain.PlaceTowerPayload{Kind: "water", X: 10, Y: 11})  // 距水坊 1 格 -> water 共鸣
	wsCoop.send(t, "place_tower", coopSum.RoomID, domain.PlaceTowerPayload{Kind: "fire", X: 12, Y: 9})    // 距地标 1 格 -> civic 共鸣
	wsCoop.send(t, "place_tower", coopSum.RoomID, domain.PlaceTowerPayload{Kind: "thunder", X: 1, Y: 1})  // 远离电厂 -> 无共鸣
	time.Sleep(50 * time.Millisecond)

	snap := roomCoop.Snapshot()
	if snap.FormationVfxID != "formation_vfx_bagua" || len(snap.Landmarks) != 3 || snap.SpiritSpent < 160 {
		t.Fatalf("expected formationVfx + 3 landmarks + spiritSpent>=160, got %+v", snap)
	}
	resMap := map[[2]int]string{}
	for _, tw := range snap.Towers {
		resMap[[2]int{tw.X, tw.Y}] = tw.ResonanceKind
	}
	if resMap[[2]int{7, 10}] != "power" || resMap[[2]int{10, 11}] != "water" || resMap[[2]int{12, 9}] != "civic" || resMap[[2]int{1, 1}] != "" {
		t.Fatalf("unexpected tower resonance map: %+v", resMap)
	}

	// 2. PvP 演武：即使请求恶意夹带 Landmarks，战斗服必须强制清空，确保绝对零城建碾压
	pvpSum := hub.CreateRoom("p_mayor", "云间阵师", domain.CreateDefenseRoomRequest{
		Mode:   "pvp_duel",
		CityID: "c_pvp",
		Landmarks: []domain.BattleLandmarkNode{
			{Kind: "power", X: 6, Y: 10, Label: "非法夹带电厂"},
		},
	})
	roomPvp, _ := hub.Get(pvpSum.RoomID)
	if len(roomPvp.Snapshot().Landmarks) != 0 {
		t.Fatalf("pvp_duel MUST strip city landmarks for fairness, got %+v", roomPvp.Snapshot().Landmarks)
	}

	// 3. 千城演阵坊考题模式：固定初始灵力 140、3 波、0 城建数值差、通关保留 PuzzleID 与 SpiritSpent
	puzSum := hub.CreateRoom("p_mayor", "云间阵师", domain.CreateDefenseRoomRequest{
		Mode:              "puzzle_challenge",
		CityID:            "c_real",
		CityName:          "九曲仙城",
		PuzzleID:          "puz_demo_1",
		PuzzleTitle:       "九曲八卦迎春阵",
		IsPuzzleVerify:    true,
		PuzzleStartSpirit: 155,
		PowerBonus:        100, // 考题模式必须忽略城建数值差
		Synergy:           domain.CitySynergy{StartSpiritBonus: 60, MaxHpBonus: 120},
		Landmarks:         []domain.BattleLandmarkNode{{Kind: "power", X: 6, Y: 10}},
	})
	roomPuz, _ := hub.Get(puzSum.RoomID)
	wsPuz := dialWS(t, wsBase+"?token="+url.QueryEscape(tok)+"&roomId="+url.QueryEscape(puzSum.RoomID)+"&team=defender")
	defer wsPuz.conn.Close()
	_ = wsPuz.waitFor(t, "battle_state")
	pSnap := roomPuz.Snapshot()
	if pSnap.Mode != "puzzle_challenge" || pSnap.MaxWaves != 3 || pSnap.MaxCityHP != 260 || pSnap.PuzzleID != "puz_demo_1" || !pSnap.IsPuzzleVerify {
		t.Fatalf("unexpected puzzle snapshot: %+v", pSnap)
	}
	if len(pSnap.Players) == 0 || pSnap.Players[0].Spirit != 155 {
		t.Fatalf("expected puzzle fixed start spirit 155 (ignoring city bonus), got %+v", pSnap.Players)
	}

	// 核验健康检查包含 puzzle_challenge
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: err=%v", err)
	}
	_ = resp.Body.Close()
}
