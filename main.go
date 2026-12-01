package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"defense_node/internal/actor"
	"defense_node/internal/auth"
	"defense_node/internal/server"
)

type Config struct {
	ListenAddr  string `json:"listen_addr"`
	PublicWsURL string `json:"public_ws_url"`
	CityNodeURL string `json:"city_node_url"`
	TokenSecret string `json:"token_secret"`
	TickMs      int    `json:"tick_ms"`
	NodeID      string `json:"node_id"`
}

func loadConfig(path string) Config {
	cfg := Config{
		ListenAddr:  ":18081",
		CityNodeURL: "http://127.0.0.1:18080",
		TokenSecret: "yunjian-dev-secret-change-in-prod",
		TickMs:      100,
		NodeID:      "yunjian-defense-node-1",
	}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	if v := os.Getenv("DEFENSE_NODE_LISTEN"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("CITY_NODE_URL"); v != "" {
		cfg.CityNodeURL = v
	}
	if v := os.Getenv("CITY_NODE_TOKEN_SECRET"); v != "" {
		cfg.TokenSecret = v
	}
	return cfg
}

func main() {
	cfgPath := flag.String("f", "etc/defense_node.json", "path to defense_node config file")
	flag.Parse()

	cfg := loadConfig(*cfgPath)
	tokens := auth.NewTokenManager(cfg.TokenSecret, 24*time.Hour)
	hub := actor.NewDefenseHub(cfg.TickMs, cfg.CityNodeURL, tokens)
	srv := server.NewServer(cfg.NodeID, cfg.PublicWsURL, tokens, hub)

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
