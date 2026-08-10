package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jiujiu532/gptimage2-openai/internal/client"
	"github.com/jiujiu532/gptimage2-openai/internal/config"
	"github.com/jiujiu532/gptimage2-openai/internal/server"
)

func main() {
	cfg := config.FromEnv()
	if cfg.Email == "" && cfg.SessionToken == "" {
		log.Println("warning: GPTIMAGE2_EMAIL / GPTIMAGE2_SESSION_TOKEN not set; requests will fail until configured")
	}

	cli, err := client.New(cfg)
	if err != nil {
		log.Fatalf("client: %v", err)
	}
	srv := server.New(cfg, cli)

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("gptimage2-openai listening on %s (upstream=%s model=%s)", cfg.Addr, cfg.BaseURL, cfg.DefaultModel)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Println(err)
		os.Exit(1)
	}
}
