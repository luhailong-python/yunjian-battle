package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
)

func newTestSecurityServer(t *testing.T, cfg SecurityConfig) (*Server, func()) {
	t.Helper()
	tokens := auth.NewTokenManager("test-security-secret-at-least-24-bytes", time.Hour)
	hub := actor.NewDefenseHub(100, "", tokens)
	srv := NewServer("defense-sec-test", "", tokens, hub)
	srv.SetSecurityConfig(cfg)
	return srv, hub.Shutdown
}

func TestSecurityHeaders(t *testing.T) {
	srv, cleanup := newTestSecurityServer(t, DefaultSecurityConfig())
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "198.51.100.10:12345"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
}

func TestCORSAllowlistAllowAndReject(t *testing.T) {
	// 1. Default empty allowlist uses wildcard in dev mode.
	devSrv, cleanupDev := newTestSecurityServer(t, DefaultSecurityConfig())
	defer cleanupDev()

	devReq := httptest.NewRequest(http.MethodOptions, "/api/v1/defense/rotation", nil)
	devReq.Header.Set("Origin", "https://any.example")
	devRec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusNoContent {
		t.Fatalf("dev OPTIONS status = %d, want 204", devRec.Code)
	}
	if got := devRec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("dev ACAO = %q, want *", got)
	}

	// 2. Explicit allowlist matches allowed origin with Vary: Origin and rejects others.
	prodSrv, cleanupProd := newTestSecurityServer(t, SecurityConfig{
		AllowedOrigins: ParseAllowedOrigins("https://play.yunjian.example, https://cdn.yunjian.example"),
		RateLimitRPS:   60,
		RateLimitBurst: 120,
	})
	defer cleanupProd()
	h := prodSrv.Handler()

	// Allowed GET
	okReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	okReq.Header.Set("Origin", "https://play.yunjian.example")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("allowed GET status = %d, want 200", okRec.Code)
	}
	if got := okRec.Header().Get("Access-Control-Allow-Origin"); got != "https://play.yunjian.example" {
		t.Fatalf("allowed ACAO = %q, want https://play.yunjian.example", got)
	}
	if !strings.Contains(okRec.Header().Get("Vary"), "Origin") {
		t.Fatalf("expected Vary: Origin, got %q", okRec.Header().Get("Vary"))
	}

	// Allowed OPTIONS preflight
	okOpt := httptest.NewRequest(http.MethodOptions, "/api/v1/defense/rooms", nil)
	okOpt.Header.Set("Origin", "https://cdn.yunjian.example")
	okOptRec := httptest.NewRecorder()
	h.ServeHTTP(okOptRec, okOpt)
	if okOptRec.Code != http.StatusNoContent {
		t.Fatalf("allowed OPTIONS status = %d, want 204", okOptRec.Code)
	}
	if got := okOptRec.Header().Get("Access-Control-Allow-Origin"); got != "https://cdn.yunjian.example" {
		t.Fatalf("allowed OPTIONS ACAO = %q", got)
	}

	// Rejected GET (no ACAO header)
	badGet := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	badGet.Header.Set("Origin", "https://evil.example")
	badGetRec := httptest.NewRecorder()
	h.ServeHTTP(badGetRec, badGet)
	if got := badGetRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed GET should not emit ACAO, got %q", got)
	}
	if !strings.Contains(badGetRec.Header().Get("Vary"), "Origin") {
		t.Fatalf("disallowed GET should emit Vary: Origin")
	}

	// Rejected OPTIONS preflight -> 403
	badOpt := httptest.NewRequest(http.MethodOptions, "/api/v1/defense/rooms", nil)
	badOpt.Header.Set("Origin", "https://evil.example")
	badOptRec := httptest.NewRecorder()
	h.ServeHTTP(badOptRec, badOpt)
	if badOptRec.Code != http.StatusForbidden {
		t.Fatalf("disallowed OPTIONS status = %d, want 403", badOptRec.Code)
	}
	if got := badOptRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed OPTIONS should not emit ACAO, got %q", got)
	}
}

func TestRateLimiterReturns429AndRetryAfter(t *testing.T) {
	srv, cleanup := newTestSecurityServer(t, SecurityConfig{
		RateLimitRPS:   1,
		RateLimitBurst: 2,
		TrustProxy:     false,
	})
	defer cleanup()
	h := srv.Handler()

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = "203.0.113.5:50000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i+1, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "203.0.113.5:50001"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd request status = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("security header missing on 429 response")
	}
	var body struct {
		Ok    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 429 json: %v", err)
	}
	if body.Ok || body.Error != "rate limit exceeded" {
		t.Fatalf("unexpected 429 body: %+v", body)
	}
}

func TestRateLimiterTrustProxyXFF(t *testing.T) {
	// trustProxy=false: spoofed X-Forwarded-For must be ignored (all share RemoteAddr bucket).
	noTrustSrv, cleanupNoTrust := newTestSecurityServer(t, SecurityConfig{
		RateLimitRPS:   1,
		RateLimitBurst: 1,
		TrustProxy:     false,
	})
	defer cleanupNoTrust()
	hNoTrust := noTrustSrv.Handler()

	r1 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r1.RemoteAddr = "10.0.0.1:40001"
	r1.Header.Set("X-Forwarded-For", "198.51.100.1")
	rec1 := httptest.NewRecorder()
	hNoTrust.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first untrusted XFF request = %d, want 200", rec1.Code)
	}

	r2 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r2.RemoteAddr = "10.0.0.1:40002"
	r2.Header.Set("X-Forwarded-For", "198.51.100.2")
	rec2 := httptest.NewRecorder()
	hNoTrust.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("second untrusted XFF request = %d, want 429 (XFF must be ignored)", rec2.Code)
	}

	// trustProxy=true: distinct first XFF IPs from the same proxy RemoteAddr get separate buckets.
	trustSrv, cleanupTrust := newTestSecurityServer(t, SecurityConfig{
		RateLimitRPS:   1,
		RateLimitBurst: 1,
		TrustProxy:     true,
	})
	defer cleanupTrust()
	hTrust := trustSrv.Handler()

	t1 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	t1.RemoteAddr = "10.0.0.1:40001"
	t1.Header.Set("X-Forwarded-For", "198.51.100.11, 10.0.0.1")
	tRec1 := httptest.NewRecorder()
	hTrust.ServeHTTP(tRec1, t1)
	if tRec1.Code != http.StatusOK {
		t.Fatalf("trusted XFF client A first = %d, want 200", tRec1.Code)
	}

	t2 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	t2.RemoteAddr = "10.0.0.1:40002"
	t2.Header.Set("X-Forwarded-For", "198.51.100.22, 10.0.0.1")
	tRec2 := httptest.NewRecorder()
	hTrust.ServeHTTP(tRec2, t2)
	if tRec2.Code != http.StatusOK {
		t.Fatalf("trusted XFF client B first = %d, want 200", tRec2.Code)
	}

	t3 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	t3.RemoteAddr = "10.0.0.1:40003"
	t3.Header.Set("X-Forwarded-For", "198.51.100.11, 10.0.0.1")
	tRec3 := httptest.NewRecorder()
	hTrust.ServeHTTP(tRec3, t3)
	if tRec3.Code != http.StatusTooManyRequests {
		t.Fatalf("trusted XFF client A second = %d, want 429", tRec3.Code)
	}
}

func TestRateLimiterStaleBucketCleanup(t *testing.T) {
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	rl := NewRateLimiter(10, 10, false)
	rl.nowFunc = func() time.Time { return now }
	rl.lastCleanup = now

	if !rl.Allow("198.51.100.1") || !rl.Allow("198.51.100.2") {
		t.Fatalf("initial requests should pass")
	}
	if rl.BucketCount() != 2 {
		t.Fatalf("bucket count = %d, want 2", rl.BucketCount())
	}

	// Advance past staleTTL (5m) and trigger another Allow from a fresh IP.
	now = now.Add(6 * time.Minute)
	if !rl.Allow("198.51.100.3") {
		t.Fatalf("fresh client should pass")
	}
	if rl.BucketCount() != 1 {
		t.Fatalf("stale buckets not evicted: count = %d, want 1", rl.BucketCount())
	}
}
