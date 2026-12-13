package server

import (
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	DefaultRateLimitRPS   = 60.0
	DefaultRateLimitBurst = 120
	rateLimitStaleTTL     = 5 * time.Minute
	rateLimitCleanupEvery = 1 * time.Minute
	rateLimitMaxBuckets   = 10000
)

// SecurityConfig controls HTTP security headers, CORS allowlist, proxy trust, and rate limiting.
type SecurityConfig struct {
	AllowedOrigins []string
	TrustProxy     bool
	RateLimitRPS   float64
	RateLimitBurst int
}

func DefaultSecurityConfig() SecurityConfig {
	return SecurityConfig{
		RateLimitRPS:   DefaultRateLimitRPS,
		RateLimitBurst: DefaultRateLimitBurst,
	}
}

// ParseAllowedOrigins splits a comma-separated origin list into trimmed non-empty origins.
func ParseAllowedOrigins(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
	lastSeen   time.Time
}

// RateLimiter enforces per-IP token-bucket rate limiting with lazy stale-bucket eviction.
type RateLimiter struct {
	mu              sync.Mutex
	rate            float64
	burst           int
	trustProxy      bool
	staleTTL        time.Duration
	cleanupInterval time.Duration
	lastCleanup     time.Time
	nowFunc         func() time.Time
	buckets         map[string]*tokenBucket
}

func NewRateLimiter(rps float64, burst int, trustProxy bool) *RateLimiter {
	if rps <= 0 {
		rps = DefaultRateLimitRPS
	}
	if burst <= 0 {
		burst = DefaultRateLimitBurst
	}
	now := time.Now()
	return &RateLimiter{
		rate:            rps,
		burst:           burst,
		trustProxy:      trustProxy,
		staleTTL:        rateLimitStaleTTL,
		cleanupInterval: rateLimitCleanupEvery,
		lastCleanup:     now,
		nowFunc:         time.Now,
		buckets:         make(map[string]*tokenBucket),
	}
}

func (rl *RateLimiter) now() time.Time {
	if rl.nowFunc != nil {
		return rl.nowFunc()
	}
	return time.Now()
}

// Allow consumes one token for ip and returns whether the request is permitted.
func (rl *RateLimiter) Allow(ip string) bool {
	if ip == "" {
		ip = "unknown"
	}
	now := rl.now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if now.Sub(rl.lastCleanup) >= rl.cleanupInterval || len(rl.buckets) > rateLimitMaxBuckets {
		rl.cleanupLocked(now)
	}

	b, ok := rl.buckets[ip]
	if !ok {
		rl.buckets[ip] = &tokenBucket{
			tokens:     float64(rl.burst) - 1.0,
			lastRefill: now,
			lastSeen:   now,
		}
		return true
	}

	if elapsed := now.Sub(b.lastRefill).Seconds(); elapsed > 0 {
		b.tokens = math.Min(float64(rl.burst), b.tokens+elapsed*rl.rate)
	}
	b.lastRefill = now
	b.lastSeen = now
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true
	}
	return false
}

func (rl *RateLimiter) cleanupLocked(now time.Time) {
	for ip, b := range rl.buckets {
		if now.Sub(b.lastSeen) > rl.staleTTL {
			delete(rl.buckets, ip)
		}
	}
	rl.lastCleanup = now
}

func (rl *RateLimiter) BucketCount() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.buckets)
}

// ClientIP resolves the client IP, honoring X-Forwarded-For / X-Real-IP only when trustProxy is true.
func (rl *RateLimiter) ClientIP(r *http.Request) string {
	if rl.trustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			first := xff
			if idx := strings.IndexByte(xff, ','); idx >= 0 {
				first = xff[:idx]
			}
			if ip := normalizeIPToken(first); ip != "" {
				return ip
			}
		}
		if xri := normalizeIPToken(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	return normalizeIPToken(r.RemoteAddr)
}

func normalizeIPToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return strings.TrimSpace(host)
	}
	return s
}

func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rl.Allow(rl.ClientIP(r)) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"ok":    false,
				"error": "rate limit exceeded",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func withCORS(allowedOrigins []string, next http.Handler) http.Handler {
	allowSet := make(map[string]struct{}, len(allowedOrigins))
	allowWildcard := false
	for _, o := range allowedOrigins {
		trimmed := strings.TrimSpace(o)
		if trimmed == "" {
			continue
		}
		if trimmed == "*" {
			allowWildcard = true
		}
		allowSet[trimmed] = struct{}{}
	}
	restrict := len(allowSet) > 0 && !allowWildcard

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !restrict {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Add("Vary", "Origin")
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if _, ok := allowSet[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if r.Method == http.MethodOptions {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"ok":    false,
					"error": "origin not allowed",
				})
				return
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}
