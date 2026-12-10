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
)

func TestFinishedRoomTickerStopAndExpiredHubEviction(t *testing.T) {
	tokens := auth.NewTokenManager("lifecycle-secret", time.Hour)
	hub := actor.NewDefenseHub(50, "", tokens)
	defer hub.Shutdown()

	now := time.Unix(1790000000, 0)
	hub.SetNowFunc(func() time.Time { return now })

	srv := NewServer("defense-life-1", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokHost, _, _ := tokens.Issue("host_life", "玄清", "pc", "avatar_01")
	body, _ := json.Marshal(domain.CreateDefenseRoomRequest{
		Mode:       "endless_wave",
		CityID:     "city_life_1",
		CityName:   "长生仙城",
		GridWidth:  24,
		GridHeight: 24,
		PowerBonus: 60,
		WaterBonus: 60,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/defense/rooms", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tokHost)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	var createRes domain.CreateDefenseRoomResponse
	_ = json.NewDecoder(resp.Body).Decode(&createRes)
	resp.Body.Close()
	if !createRes.Ok || createRes.Room == nil {
		t.Fatalf("create room failed: %+v", createRes)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense?token=" + url.QueryEscape(tokHost) + "&roomId=" + url.QueryEscape(createRes.Room.RoomID)
	ws := dialWS(t, wsURL)
	ws.waitFor(t, "battle_state")
	ws.send(t, "withdraw_endless", createRes.Room.RoomID, map[string]any{})
	ws.waitFor(t, "match_result")
	_ = ws.conn.Close()

	// 等待 WS 断连清理 activeSessions 归零
	room, ok := hub.Get(createRes.Room.RoomID)
	if !ok {
		t.Fatalf("expected room present immediately after finish")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if room.CanEvict(time.Now().Add(15*time.Minute).Unix(), 600) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !room.CanEvict(time.Now().Add(15*time.Minute).Unix(), 600) {
		t.Fatalf("expected finished empty room eligible for eviction")
	}

	// 推进 Hub 时钟超过 10 分钟后创建新房间，旧完成房间应被清理回收
	hub.SetNowFunc(func() time.Time { return time.Now().Add(15 * time.Minute) })
	newRoom := hub.CreateRoom("host_life_2", "清风", domain.CreateDefenseRoomRequest{
		Mode: "coop_wave", CityID: "city_life_2", CityName: "清风城", GridWidth: 24, GridHeight: 24,
	})
	summaries := hub.ListSummaries()
	for _, s := range summaries {
		if s.RoomID == createRes.Room.RoomID {
			t.Fatalf("expected expired finished room %s evicted, still present in %+v", createRes.Room.RoomID, summaries)
		}
	}
	if len(summaries) != 1 || summaries[0].RoomID != newRoom.RoomID {
		t.Fatalf("unexpected summaries after eviction: %+v", summaries)
	}
}
