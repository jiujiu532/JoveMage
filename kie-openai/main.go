package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jiujiu532/kie-openai/internal/config"
	"github.com/jiujiu532/kie-openai/internal/pool"
	"github.com/jiujiu532/kie-openai/internal/server"
)

func main() {
	cfg := config.FromEnv()
	if len(cfg.APIKeys) == 0 {
		log.Fatal("set KIE_API_KEYS (comma-separated) or KIE_API_KEY")
	}

	p, err := pool.New(cfg)
	if err != nil {
		log.Fatalf("pool: %v", err)
	}

	srv := server.New(cfg, p)
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("kie-openai listening on %s (upstream=%s keys=%d model=%s)",
		cfg.Addr, cfg.BaseURL, p.Len(), cfg.DefaultModel)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Println(err)
		os.Exit(1)
	}
}
