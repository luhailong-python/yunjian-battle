package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/domain"
	"defense_node/internal/sim"
	"defense_node/internal/ws"
	"time"
)

// Server 为独立实时多人守城/演武战服提供跨平台 HTTP + WebSocket 接入（兼容 PC/Android/iOS/WebGL/微信小游戏）
type Server struct {
	nodeID      string
	publicWsURL string
	tokens      *auth.TokenManager
	hub         *actor.DefenseHub
	mux         *http.ServeMux
	security    SecurityConfig
	limiter     *RateLimiter
	sessionSeq  atomic.Int64
}

func NewServer(nodeID, publicWsURL string, tokens *auth.TokenManager, hub *actor.DefenseHub) *Server {
	sec := DefaultSecurityConfig()
	s := &Server{
		nodeID:      nodeID,
		publicWsURL: publicWsURL,
		tokens:      tokens,
		hub:         hub,
		mux:         http.NewServeMux(),
		security:    sec,
		limiter:     NewRateLimiter(sec.RateLimitRPS, sec.RateLimitBurst, sec.TrustProxy),
	}
	s.registerRoutes()
	return s
}

func (s *Server) SetSecurityConfig(cfg SecurityConfig) {
	if cfg.RateLimitRPS <= 0 {
		cfg.RateLimitRPS = DefaultRateLimitRPS
	}
	if cfg.RateLimitBurst <= 0 {
		cfg.RateLimitBurst = DefaultRateLimitBurst
	}
	cleanOrigins := make([]string, 0, len(cfg.AllowedOrigins))
	for _, o := range cfg.AllowedOrigins {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			cleanOrigins = append(cleanOrigins, trimmed)
		}
	}
	cfg.AllowedOrigins = cleanOrigins
	s.security = cfg
	s.limiter = NewRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst, cfg.TrustProxy)
}

func (s *Server) Handler() http.Handler {
	return withSecurityHeaders(withCORS(s.security.AllowedOrigins, s.limiter.Middleware(s.mux)))
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/api/v1/defense/rotation", s.handleRotation)
	s.mux.HandleFunc("/api/v1/defense/quickmatch", s.handleQuickMatch)
	s.mux.HandleFunc("/api/v1/defense/quickmatch/status", s.handleQuickMatchStatus)
	s.mux.HandleFunc("/api/v1/defense/quickmatch/cancel", s.handleQuickMatchCancel)
	s.mux.HandleFunc("/api/v1/defense/rooms", s.handleRooms)
	s.mux.HandleFunc("/ws/defense", s.handleDefenseWS)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	wa := sim.ResolveWeeklyWuxingAffix(time.Now())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"node_id":      s.nodeID,
		"service":      "yunjian-defense-node",
		"version":      "0.4.0",
		"modes":        []string{"coop_wave", "endless_wave", "festival_beast", "pvp_duel", "puzzle_challenge"},
		"weekly_affix": wa.AffixID,
	})
}

func (s *Server) handleRotation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	wa := sim.ResolveWeeklyWuxingAffix(time.Now())
	forms := make([]domain.FormationOptionDto, 0, len(sim.FormationCatalog))
	for _, f := range sim.FormationCatalog {
		forms = append(forms, domain.FormationOptionDto{
			FormationID: f.ID,
			Name:        f.Name,
			Element:     f.Element,
			CountersID:  f.CountersID,
			Description: f.Description,
		})
	}
	writeJSON(w, http.StatusOK, domain.DefenseRotationResponse{
		Ok: true,
		WeeklyAffix: domain.WeeklyAffixDto{
			AffixID:        wa.AffixID,
			Element:        wa.Element,
			Title:          wa.Title,
			PlayerBoost:    wa.PlayerBoost,
			EnemyTwist:     wa.EnemyTwist,
			WeekIndex:      wa.WeekIndex,
			NextRotateUnix: wa.NextRotateUnix,
		},
		Formations:    forms,
		Modes:         []string{"coop_wave", "endless_wave", "festival_beast", "pvp_duel", "puzzle_challenge"},
		PvpBanTargets: []string{"shield", "repair", "reinforce", "golem", "boss"},
		ZeroPayToWin:  true,
	})
}

func (s *Server) resolveWsURL(r *http.Request) string {
	if s.publicWsURL != "" {
		return s.publicWsURL
	}
	scheme := "ws"
	if r.TLS != nil || (s.security.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "wss"
	}
	return fmt.Sprintf("%s://%s/ws/defense", scheme, r.Host)
}

func (s *Server) handleQuickMatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	claims, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req domain.QuickMatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, domain.QuickMatchResponse{Ok: false, Error: "invalid json body"})
		return
	}
	resp := s.hub.QuickMatch(claims.PlayerID, claims.Nickname, claims.AvatarID, req, s.resolveWsURL(r))
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleQuickMatchStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	claims, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	resp := s.hub.QuickMatchStatus(claims.PlayerID, s.resolveWsURL(r))
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleQuickMatchCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	claims, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	canceled := s.hub.CancelQuickMatch(claims.PlayerID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "canceled": canceled})
}

func (s *Server) handleRooms(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if code := strings.TrimSpace(r.URL.Query().Get("code")); code != "" {
			room, ok := s.hub.GetByCode(code)
			if !ok {
				writeJSON(w, http.StatusNotFound, domain.ListDefenseRoomsResponse{Ok: false, Error: "未找到该邀请码对应的活跃战局"})
				return
			}
			writeJSON(w, http.StatusOK, domain.ListDefenseRoomsResponse{
				Ok:    true,
				Rooms: []domain.DefenseRoomSummary{room.Summary()},
			})
			return
		}
		writeJSON(w, http.StatusOK, domain.ListDefenseRoomsResponse{
			Ok:    true,
			Rooms: s.hub.ListSummaries(),
		})
	case http.MethodPost:
		claims, ok := s.requireAuth(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req domain.CreateDefenseRoomRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, domain.CreateDefenseRoomResponse{Ok: false, Error: "invalid json body"})
			return
		}
		summary := s.hub.CreateRoom(claims.PlayerID, claims.Nickname, req)
		wsURL := s.resolveWsURL(r)
		log.Printf("defense_node event=room_created room_id=%s mode=%s city_id=%s host=%s", summary.RoomID, summary.Mode, summary.CityID, claims.PlayerID)
		writeJSON(w, http.StatusCreated, domain.CreateDefenseRoomResponse{
			Ok:    true,
			Room:  &summary,
			WsURL: wsURL,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (s *Server) handleDefenseWS(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	roomID := strings.TrimSpace(r.URL.Query().Get("roomId"))
	if roomID == "" {
		roomID = strings.TrimSpace(r.URL.Query().Get("code"))
	}
	team := strings.TrimSpace(r.URL.Query().Get("team"))
	sharedTheme := strings.TrimSpace(r.URL.Query().Get("sharedTheme"))

	claims, err := s.tokens.Verify(token)
	if err != nil {
		http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	room, ok := s.hub.Get(roomID)
	if !ok {
		http.Error(w, "defense room not found", http.StatusNotFound)
		return
	}

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		log.Printf("defense_node event=ws_upgrade_failed err=%v", err)
		return
	}
	defer conn.Close()

	sid := fmt.Sprintf("ds_%d", s.sessionSeq.Add(1))
	session := &actor.Session{
		SessionID:     sid,
		PlayerID:      claims.PlayerID,
		Nickname:      claims.Nickname,
		AvatarID:      claims.AvatarID,
		Team:          team,
		SharedThemeID: sharedTheme,
		Outbound:      make(chan string, 128),
	}

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for frame := range session.Outbound {
			if err := conn.WriteText(frame); err != nil {
				return
			}
		}
	}()

	room.Join(session)
	defer func() {
		room.Leave(session.SessionID)
		close(session.Outbound)
		<-writeDone
	}()

	for {
		raw, err := conn.ReadText()
		if err != nil {
			return
		}
		var env domain.DefenseWsEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			continue
		}
		switch env.Type {
		case "place_tower":
			var p domain.PlaceTowerPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.PlaceTower(session, p)
			}
		case "cast_skill":
			var p domain.CastSkillPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.CastSkill(session, p)
			}
		case "dispatch_assault":
			var p domain.DispatchAssaultPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.DispatchAssault(session, p)
			}
		case "switch_team":
			var p domain.SwitchTeamPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.SwitchTeam(session, p.Team)
			}
		case "choose_blessing":
			var p domain.ChooseBlessingPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.ChooseBlessing(session, p.BlessingID)
			}
		case "reroll_blessing":
			room.RerollBlessing(session)
		case "skip_blessing":
			room.SkipBlessing(session)
		case "send_emote":
			var p domain.QuickEmotePayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.QuickEmote(session, p.EmoteID)
			}
		case "withdraw_endless":
			room.WithdrawEndless(session)
		case "select_formation":
			var p domain.SelectFormationPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.SelectFormation(session, p.FormationID)
			}
		case "ban_skill":
			var p domain.BanSkillPayload
			if err := json.Unmarshal([]byte(env.PayloadJSON), &p); err == nil {
				room.BanSkill(session, p.SkillID)
			}
		case "surrender":
			room.Surrender(session)
		case "start_match":
			room.StartMatch(session)
		}
	}
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) (auth.Claims, bool) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(h, "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "missing bearer token"})
		return auth.Claims{}, false
	}
	claims, err := s.tokens.Verify(strings.TrimPrefix(h, "Bearer "))
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": err.Error()})
		return auth.Claims{}, false
	}
	return claims, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
