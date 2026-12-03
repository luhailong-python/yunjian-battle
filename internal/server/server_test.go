package server

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/domain"
)

type wsClient struct {
	conn net.Conn
	br   *bufio.Reader
	bw   *bufio.Writer
}

func dialWS(t *testing.T, rawURL string) *wsClient {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	c, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if err != nil {
		t.Fatalf("dial tcp: %v", err)
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	key := base64.StdEncoding.EncodeToString(keyBytes[:])
	br := bufio.NewReader(c)
	bw := bufio.NewWriter(c)
	req := "GET " + u.RequestURI() + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	_, _ = bw.WriteString(req)
	_ = bw.Flush()
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "101") {
		t.Fatalf("upgrade failed: %q err=%v", line, err)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read hdr: %v", err)
		}
		if l == "\r\n" {
			break
		}
	}
	return &wsClient{conn: c, br: br, bw: bw}
}

func (c *wsClient) send(t *testing.T, msgType, roomID string, payload any) {
	t.Helper()
	p, _ := json.Marshal(payload)
	raw, _ := json.Marshal(domain.DefenseWsEnvelope{
		Type:        msgType,
		Seq:         1,
		RoomID:      roomID,
		PayloadJSON: string(p),
	})
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	n := len(raw)
	var hdr []byte
	hdr = append(hdr, 0x81)
	if n <= 125 {
		hdr = append(hdr, 0x80|byte(n))
	} else {
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := range raw {
		masked[i] = raw[i] ^ mask[i%4]
	}
	_, _ = c.bw.Write(hdr)
	_, _ = c.bw.Write(masked)
	_ = c.bw.Flush()
}

func (c *wsClient) read(t *testing.T) domain.DefenseWsEnvelope {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		t.Fatalf("read ws header: %v", err)
	}
	length := uint64(hdr[1] & 0x7F)
	if length == 126 {
		var ext [2]byte
		_, _ = io.ReadFull(c.br, ext[:])
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		_, _ = io.ReadFull(c.br, ext[:])
		length = binary.BigEndian.Uint64(ext[:])
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(c.br, buf); err != nil {
		t.Fatalf("read ws body: %v", err)
	}
	var env domain.DefenseWsEnvelope
	if err := json.Unmarshal(buf, &env); err != nil {
		t.Fatalf("unmarshal env: %v", err)
	}
	return env
}

func (c *wsClient) waitFor(t *testing.T, want string) domain.DefenseWsEnvelope {
	t.Helper()
	for i := 0; i < 80; i++ {
		env := c.read(t)
		if env.Type == want {
			return env
		}
	}
	t.Fatalf("did not receive message %q", want)
	return domain.DefenseWsEnvelope{}
}

func TestCoopDefenseModeAndSignedSettlementCallback(t *testing.T) {
	tokens := auth.NewTokenManager("shared-test-secret", time.Hour)

	var callbackVerified atomic.Bool
	callbackDone := make(chan struct{}, 1)
	cityMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cb domain.DefenseSettleCallback
		if err := json.NewDecoder(r.Body).Decode(&cb); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		canonical := fmt.Sprintf("%s|%s|%s|%t|%d|%d|%d", cb.MatchID, cb.CityID, cb.Mode, cb.Victory, cb.WavesCleared, cb.RewardSilver, cb.RewardHonor)
		if tokens.SignMessage(canonical) == cb.Signature && cb.CityID == "city_demo_1" && cb.Victory {
			callbackVerified.Store(true)
		}
		select {
		case callbackDone <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer cityMock.Close()

	hub := actor.NewDefenseHub(100, cityMock.URL, tokens)
	defer hub.Shutdown()
	srv := NewServer("defense-test-1", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokA, _, _ := tokens.Issue("zhaoyun", "赵云", "pc", "avatar_07")
	tokB, _, _ := tokens.Issue("gongsun", "公孙胜", "webgl_wx", "avatar_08")

	body, _ := json.Marshal(domain.CreateDefenseRoomRequest{
		Mode:       "coop_wave",
		CityID:     "city_demo_1",
		CityName:   "云岫仙城",
		GridWidth:  24,
		GridHeight: 24,
		PowerBonus: 100,
		WaterBonus: 80,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/defense/rooms", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tokA)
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
	roomID := createRes.Room.RoomID

	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"
	wsA := dialWS(t, wsBase+"?token="+url.QueryEscape(tokA)+"&roomId="+url.QueryEscape(roomID))
	defer wsA.conn.Close()
	wsA.waitFor(t, "battle_state")

	wsB := dialWS(t, wsBase+"?token="+url.QueryEscape(tokB)+"&roomId="+url.QueryEscape(roomID))
	defer wsB.conn.Close()
	wsB.waitFor(t, "battle_state")

	// 双人沿城内主干道布置雷/水/火防御阵塔（形成交叉火力）
	wsA.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 5, Y: 9})
	wsA.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 8, Y: 9})
	wsA.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "fire", X: 11, Y: 9})
	wsB.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "water", X: 6, Y: 11})
	wsB.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "fire", X: 9, Y: 11})
	wsB.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 12, Y: 11})
	wsB.send(t, "cast_skill", roomID, domain.CastSkillPayload{Skill: "reinforce"})
	wsA.send(t, "cast_skill", roomID, domain.CastSkillPayload{Skill: "shield"})

	room, _ := hub.Get(roomID)
	// 确定性推进足够多 100ms 步长让全部 5 波妖潮被防塔击溃
	for i := 0; i < 40; i++ {
		if room.Snapshot().Status == "finished" {
			break
		}
		room.StepTicks(60)
		// 中途补两座塔与一次抢修/灵力驰援
		if i == 3 {
			wsA.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 5, Y: 9}) // 升至 2 级
			wsB.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "fire", X: 9, Y: 11})   // 升至 2 级
			wsA.send(t, "cast_skill", roomID, domain.CastSkillPayload{Skill: "repair"})
		}
	}

	resEnv := wsA.waitFor(t, "match_result")
	var matchRes domain.MatchResultEvent
	_ = json.Unmarshal([]byte(resEnv.PayloadJSON), &matchRes)
	if !matchRes.DefenderVictory || matchRes.TotalKills < 20 || matchRes.RewardSilver <= 0 {
		t.Fatalf("expected co-op victory with kills and rewards, got %+v", matchRes)
	}

	select {
	case <-callbackDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for signed settlement callback to city_node")
	}
	if !callbackVerified.Load() {
		t.Fatalf("HMAC signature verification failed on defense_node -> city_node callback")
	}
}

func TestPvPDuelModeDefenderVsAttacker(t *testing.T) {
	tokens := auth.NewTokenManager("pvp-secret", time.Hour)
	hub := actor.NewDefenseHub(100, "", tokens)
	defer hub.Shutdown()
	srv := NewServer("defense-pvp-1", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokDef, _, _ := tokens.Issue("sunquan", "孙权守城", "pc", "avatar_01")
	tokAtk, _, _ := tokens.Issue("niuwang", "攻城演武使", "android", "avatar_04")

	body, _ := json.Marshal(domain.CreateDefenseRoomRequest{
		Mode:       "pvp_duel",
		CityID:     "city_pvp_1",
		CityName:   "建业演武城",
		GridWidth:  24,
		GridHeight: 24,
		PowerBonus: 40,
		WaterBonus: 40,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/defense/rooms", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tokDef)
	resp, _ := http.DefaultClient.Do(req)
	var createRes domain.CreateDefenseRoomResponse
	_ = json.NewDecoder(resp.Body).Decode(&createRes)
	resp.Body.Close()
	roomID := createRes.Room.RoomID

	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"
	wsDef := dialWS(t, wsBase+"?token="+url.QueryEscape(tokDef)+"&roomId="+url.QueryEscape(roomID)+"&team=defender")
	defer wsDef.conn.Close()
	wsDef.waitFor(t, "battle_state")

	wsAtk := dialWS(t, wsBase+"?token="+url.QueryEscape(tokAtk)+"&roomId="+url.QueryEscape(roomID)+"&team=attacker")
	defer wsAtk.conn.Close()
	wsAtk.waitFor(t, "battle_state")

	// 权限校验：攻城方尝试造防塔必须被拒
	wsAtk.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 6, Y: 9})
	errEnv := wsAtk.waitFor(t, "error")
	var ep domain.ErrorPayload
	_ = json.Unmarshal([]byte(errEnv.PayloadJSON), &ep)
	if ep.Code != "DEFENDER_ONLY" {
		t.Fatalf("expected DEFENDER_ONLY for attacker placing tower, got %+v", ep)
	}

	// 守方放防塔，攻方主动派兵（小妖冲锋 + 石傀攻城），每次等服务端回推 battle_state 确保消息已进入 Actor 队列
	wsDef.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 7, Y: 9})
	wsDef.waitFor(t, "battle_state")
	wsDef.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "water", X: 9, Y: 11})
	wsDef.waitFor(t, "battle_state")
	wsAtk.send(t, "dispatch_assault", roomID, domain.DispatchAssaultPayload{Kind: "imp", Count: 2})
	wsAtk.waitFor(t, "battle_state")
	wsAtk.send(t, "dispatch_assault", roomID, domain.DispatchAssaultPayload{Kind: "golem", Count: 1})
	wsAtk.waitFor(t, "battle_state")

	room, _ := hub.Get(roomID)
	// 推进 25 步验证攻方派出的敌兵真实出场并交战，再推进至 90s 演武结束
	room.StepTicks(25)
	midSnap := room.Snapshot()
	if len(midSnap.Towers) != 2 {
		t.Fatalf("expected 2 defender towers, got %d", len(midSnap.Towers))
	}
	if len(midSnap.Enemies) == 0 && midSnap.TotalKills == 0 {
		t.Fatalf("expected attacker dispatched units in arena or already engaged")
	}

	for i := 0; i < 20 && room.Snapshot().Status != "finished"; i++ {
		room.StepTicks(60)
	}
	resEnv := wsDef.waitFor(t, "match_result")
	var res domain.MatchResultEvent
	_ = json.Unmarshal([]byte(resEnv.PayloadJSON), &res)
	if res.Mode != "pvp_duel" || res.WinnerTeam == "" {
		t.Fatalf("unexpected pvp duel match result: %+v", res)
	}
}

func TestInviteCodeSynergyElementalComboAndBlessings(t *testing.T) {
	tokens := auth.NewTokenManager("synergy-test-secret", time.Hour)
	hub := actor.NewDefenseHub(100, "", tokens)
	defer hub.Shutdown()
	srv := NewServer("defense-syn-1", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokHost, _, _ := tokens.Issue("host_yun", "青云房主", "pc", "avatar_01")
	tokMate, _, _ := tokens.Issue("mate_wx", "微信好友", "wx_minigame", "avatar_05")

	// 1. 携带城建建筑联动词条与房主视觉主题创建协同守城房
	body, _ := json.Marshal(domain.CreateDefenseRoomRequest{
		Mode:          "coop_wave",
		CityID:        "city_syn_1",
		CityName:      "青云仙城",
		GridWidth:     24,
		GridHeight:    24,
		PowerBonus:    90,
		WaterBonus:    80,
		SharedThemeID: "theme_spring_festival",
		Synergy: domain.CitySynergy{
			ThunderHastePct:  20,
			WaterSlowPct:     20,
			RepairBoostPct:   30,
			StartSpiritBonus: 40,
			MaxHpBonus:       80,
		},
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
	if !createRes.Ok || createRes.Room == nil || len(createRes.Room.InviteCode) != 6 {
		t.Fatalf("expected valid 6-char inviteCode, got %+v", createRes.Room)
	}
	code := createRes.Room.InviteCode
	if createRes.Room.SharedThemeID != "theme_spring_festival" {
		t.Fatalf("expected sharedThemeId propagated, got %q", createRes.Room.SharedThemeID)
	}

	// 2. 好友通过邀请码查房并直接凭邀请码接入 WebSocket
	lookupResp, err := http.Get(ts.URL + "/api/v1/defense/rooms?code=" + url.QueryEscape(code))
	if err != nil {
		t.Fatalf("lookup by code: %v", err)
	}
	var listRes domain.ListDefenseRoomsResponse
	_ = json.NewDecoder(lookupResp.Body).Decode(&listRes)
	lookupResp.Body.Close()
	if !listRes.Ok || len(listRes.Rooms) != 1 || listRes.Rooms[0].InviteCode != code {
		t.Fatalf("lookup by invite code failed: %+v", listRes)
	}

	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"
	wsHost := dialWS(t, wsBase+"?token="+url.QueryEscape(tokHost)+"&code="+url.QueryEscape(code))
	defer wsHost.conn.Close()
	wsHost.waitFor(t, "battle_state")

	wsMate := dialWS(t, wsBase+"?token="+url.QueryEscape(tokMate)+"&code="+url.QueryEscape(code))
	defer wsMate.conn.Close()
	wsMate.waitFor(t, "battle_state")

	// 3. 布置寒水塔 + 雷霆塔形成「水雷感电」元素联动，并打完第 1 波触发二选一道家祝福
	roomID := createRes.Room.RoomID
	wsHost.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "water", X: 4, Y: 9})
	wsHost.waitFor(t, "battle_state")
	wsHost.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 6, Y: 9})
	wsHost.waitFor(t, "battle_state")
	wsMate.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 8, Y: 9})
	wsMate.waitFor(t, "battle_state")
	wsMate.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "fire", X: 10, Y: 9})
	wsMate.waitFor(t, "battle_state")

	room, _ := hub.GetByCode(code)
	if room == nil {
		t.Fatalf("GetByCode returned nil")
	}

	var blessedSnap domain.BattleStateSnapshot
	for i := 0; i < 40; i++ {
		room.StepTicks(5)
		sn := room.Snapshot()
		if len(sn.PendingBlessings) == 2 {
			blessedSnap = sn
			break
		}
	}
	if len(blessedSnap.PendingBlessings) != 2 {
		t.Fatalf("expected 2 pending Daoist blessings after wave 1 clear, got %+v", blessedSnap.PendingBlessings)
	}
	if blessedSnap.ComboCount <= 0 {
		t.Fatalf("expected water+thunder elemental combo count > 0, got %d", blessedSnap.ComboCount)
	}
	if len(blessedSnap.SynergySummary) < 3 {
		t.Fatalf("expected city synergy summary tags, got %v", blessedSnap.SynergySummary)
	}

	waitState := func(pred func(domain.BattleStateSnapshot) bool) domain.BattleStateSnapshot {
		for i := 0; i < 120; i++ {
			env := wsHost.waitFor(t, "battle_state")
			var st domain.BattleStateSnapshot
			if err := json.Unmarshal([]byte(env.PayloadJSON), &st); err == nil && pred(st) {
				return st
			}
		}
		t.Fatalf("timed out waiting for expected battle_state")
		return domain.BattleStateSnapshot{}
	}

	// 4. 验证纯自愿重随 1 次 + 选取二选一祝福立即生效
	wsHost.send(t, "reroll_blessing", roomID, domain.RerollBlessingPayload{UsedAdFreeCard: true})
	afterReroll := waitState(func(st domain.BattleStateSnapshot) bool {
		return st.BlessingRerollsLeft == 0 && len(st.PendingBlessings) == 2
	})
	chosenID := afterReroll.PendingBlessings[0].BlessingID
	wsHost.send(t, "choose_blessing", roomID, domain.ChooseBlessingPayload{BlessingID: chosenID})
	afterChoose := waitState(func(st domain.BattleStateSnapshot) bool {
		return len(st.PendingBlessings) == 0 && len(st.ActiveBlessings) == 1 && st.ActiveBlessings[0] == chosenID
	})
	if len(afterChoose.ActiveBlessings) != 1 || afterChoose.ActiveBlessings[0] != chosenID {
		t.Fatalf("expected chosen blessing %q active, got %+v", chosenID, afterChoose.ActiveBlessings)
	}
}

func TestEndlessModeRoomAffixSkipBlessingTeamThemeShareAndEmotes(t *testing.T) {
	tokens := auth.NewTokenManager("endless-secret", time.Hour)
	hub := actor.NewDefenseHub(100, "", tokens)
	defer hub.Shutdown()
	srv := NewServer("defense-endless-1", "", tokens, hub)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tokHost, _, _ := tokens.Issue("host_free", "免费房主", "pc", "avatar_01")
	tokMate, _, _ := tokens.Issue("mate_spring", "招财队友", "wx_minigame", "avatar_06")

	// 房主无节庆皮肤（使用经典主题）开「无尽妖潮 + 招财天降词缀」房间
	body, _ := json.Marshal(domain.CreateDefenseRoomRequest{
		Mode:          "endless_wave",
		RoomAffix:     "wealth_rain",
		CityID:        "city_endless_1",
		CityName:      "长青仙城",
		GridWidth:     24,
		GridHeight:    24,
		PowerBonus:    80,
		WaterBonus:    80,
		SharedThemeID: "theme_classic",
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/defense/rooms", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tokHost)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create endless room: %v", err)
	}
	var createRes domain.CreateDefenseRoomResponse
	_ = json.NewDecoder(resp.Body).Decode(&createRes)
	resp.Body.Close()
	if !createRes.Ok || createRes.Room.Mode != "endless_wave" || createRes.Room.RoomAffix != "wealth_rain" || createRes.Room.MaxWaves != 99 {
		t.Fatalf("unexpected endless room: %+v", createRes.Room)
	}
	roomID := createRes.Room.RoomID

	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/defense"
	wsHost := dialWS(t, wsBase+"?token="+url.QueryEscape(tokHost)+"&roomId="+url.QueryEscape(roomID))
	defer wsHost.conn.Close()
	wsHost.waitFor(t, "battle_state")

	// 拥有春节招财主题的队友加入后，全房自动免费共享其视觉氛围（0 数值加成）
	wsMate := dialWS(t, wsBase+"?token="+url.QueryEscape(tokMate)+"&roomId="+url.QueryEscape(roomID)+"&sharedTheme=theme_spring_festival")
	defer wsMate.conn.Close()
	wsMate.waitFor(t, "battle_state")

	room, _ := hub.Get(roomID)
	snap := room.Snapshot()
	if snap.SharedThemeID != "theme_spring_festival" || snap.SharedThemeBy != "招财队友" {
		t.Fatalf("expected teammate theme share active, got id=%q by=%q", snap.SharedThemeID, snap.SharedThemeBy)
	}

	// 验证战局快捷表情广播
	wsMate.send(t, "send_emote", roomID, domain.QuickEmotePayload{EmoteID: "thunder_water"})
	emEnv := wsHost.waitFor(t, "emote_broadcast")
	var em domain.QuickEmotePayload
	_ = json.Unmarshal([]byte(emEnv.PayloadJSON), &em)
	if em.EmoteID != "thunder_water" || em.SenderName != "招财队友" {
		t.Fatalf("unexpected battle emote broadcast: %+v", em)
	}

	// 放塔清掉第 1 波后验证「跳过祝福换 +35 灵力」
	wsHost.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 5, Y: 9})
	wsHost.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "water", X: 7, Y: 9})
	wsMate.send(t, "place_tower", roomID, domain.PlaceTowerPayload{Kind: "thunder", X: 9, Y: 9})
	var beforeSkip domain.BattleStateSnapshot
	for i := 0; i < 40; i++ {
		room.StepTicks(5)
		st := room.Snapshot()
		if len(st.PendingBlessings) == 2 {
			beforeSkip = st
			break
		}
	}
	if len(beforeSkip.PendingBlessings) != 2 {
		t.Fatalf("expected 2 pending blessings after wave 1 in endless mode")
	}
	hostSpiritBefore := 0
	for _, p := range beforeSkip.Players {
		if p.Nickname == "免费房主" {
			hostSpiritBefore = p.Spirit
		}
	}
	wsHost.send(t, "skip_blessing", roomID, map[string]any{})
	findSpirit := func(st domain.BattleStateSnapshot, nick string) int {
		for _, p := range st.Players {
			if p.Nickname == nick {
				return p.Spirit
			}
		}
		return 0
	}
	var afterSkip domain.BattleStateSnapshot
	for i := 0; i < 200; i++ {
		env := wsHost.waitFor(t, "battle_state")
		var st domain.BattleStateSnapshot
		if json.Unmarshal([]byte(env.PayloadJSON), &st) == nil && len(st.PendingBlessings) == 0 && findSpirit(st, "免费房主") >= hostSpiritBefore+30 {
			afterSkip = st
			break
		}
	}
	hostSpiritAfter := findSpirit(afterSkip, "免费房主")
	if hostSpiritAfter < hostSpiritBefore+30 {
		t.Fatalf("expected skip_blessing spirit bonus (+35), before=%d after=%d", hostSpiritBefore, hostSpiritAfter)
	}

	// 验证无尽模式「随时撤离领奖」（随时玩、随时停）
	wsHost.send(t, "withdraw_endless", roomID, map[string]any{})
	resEnv := wsHost.waitFor(t, "match_result")
	var res domain.MatchResultEvent
	_ = json.Unmarshal([]byte(resEnv.PayloadJSON), &res)
	if !res.DefenderVictory || res.Mode != "endless_wave" || res.RewardSilver <= 0 {
		t.Fatalf("unexpected endless withdraw result: %+v", res)
	}
}
