package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/server"
)

const (
	defaultDevTokenSecret = "yunjian-dev-secret-change-in-prod"
	minProdSecretLen      = 24
)

type Config struct {
	ListenAddr     string   `json:"listen_addr"`
	PublicWsURL    string   `json:"public_ws_url"`
	CityNodeURL    string   `json:"city_node_url"`
	TokenSecret    string   `json:"token_secret"`
	TickMs         int      `json:"tick_ms"`
	NodeID         string   `json:"node_id"`
	Env            string   `json:"env"`
	AllowedOrigins []string `json:"allowed_origins"`
	TrustProxy     bool     `json:"trust_proxy"`
	RateLimitRPS   float64  `json:"rate_limit_rps"`
	RateLimitBurst int      `json:"rate_limit_burst"`
}

func loadConfig(path string) Config {
	cfg := Config{
		ListenAddr:     ":18081",
		CityNodeURL:    "http://127.0.0.1:18080",
		TokenSecret:    defaultDevTokenSecret,
		TickMs:         100,
		NodeID:         "yunjian-defense-node-1",
		RateLimitRPS:   server.DefaultRateLimitRPS,
		RateLimitBurst: server.DefaultRateLimitBurst,
	}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	if v := os.Getenv("DEFENSE_NODE_LISTEN"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("DEFENSE_PUBLIC_WS_URL"); v != "" {
		cfg.PublicWsURL = v
	}
	if v := os.Getenv("CITY_NODE_URL"); v != "" {
		cfg.CityNodeURL = v
	}
	if v := os.Getenv("CITY_NODE_TOKEN_SECRET"); v != "" {
		cfg.TokenSecret = v
	}
	if v := os.Getenv("YUNJIAN_ENV"); v != "" {
		cfg.Env = strings.TrimSpace(v)
	}
	if v := os.Getenv("YUNJIAN_CORS_ORIGINS"); v != "" {
		cfg.AllowedOrigins = server.ParseAllowedOrigins(v)
	}
	if v := os.Getenv("YUNJIAN_TRUST_PROXY"); v != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			cfg.TrustProxy = b
		}
	}
	if v := os.Getenv("YUNJIAN_RATE_LIMIT_RPS"); v != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && f > 0 {
			cfg.RateLimitRPS = f
		}
	}
	if v := os.Getenv("YUNJIAN_RATE_LIMIT_BURST"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.RateLimitBurst = n
		}
	}
	return cfg
}

func validateProductionConfig(cfg Config) error {
	if !strings.EqualFold(strings.TrimSpace(cfg.Env), "production") {
		return nil
	}
	secret := strings.TrimSpace(cfg.TokenSecret)
	if secret == "" || secret == defaultDevTokenSecret || len(secret) < minProdSecretLen {
		return errors.New("CITY_NODE_TOKEN_SECRET must be set to a strong secret (>=24 chars) when YUNJIAN_ENV=production")
	}
	return nil
}

func main() {
	cfgPath := flag.String("f", "etc/defense_node.json", "path to defense_node config file")
	flag.Parse()

	cfg := loadConfig(*cfgPath)
	if err := validateProductionConfig(cfg); err != nil {
		log.Fatalf("defense_node event=startup_blocked err=%v", err)
	}
	tokens := auth.NewTokenManager(cfg.TokenSecret, 24*time.Hour)
	hub := actor.NewDefenseHub(cfg.TickMs, cfg.CityNodeURL, tokens)
	srv := server.NewServer(cfg.NodeID, cfg.PublicWsURL, tokens, hub)
	srv.SetSecurityConfig(server.SecurityConfig{
		AllowedOrigins: cfg.AllowedOrigins,
		TrustProxy:     cfg.TrustProxy,
		RateLimitRPS:   cfg.RateLimitRPS,
		RateLimitBurst: cfg.RateLimitBurst,
	})

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("defense_node event=listening node_id=%s addr=%s city_node_url=%s", cfg.NodeID, cfg.ListenAddr, cfg.CityNodeURL)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("defense_node event=listen_failed err=%v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("defense_node event=shutdown_signal signal=%s", sig.String())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	hub.Shutdown()
	log.Printf("defense_node event=shutdown_complete")
}
