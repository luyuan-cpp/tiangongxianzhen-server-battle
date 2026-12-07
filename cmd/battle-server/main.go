package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/server"
)

const defaultDevSecret = "tg-dev-shared-secret-change-in-prod"

func main() {
	addr := envOr("TG_BATTLE_ADDR", ":19200")
	env := strings.ToLower(envOr("TG_ENV", "dev"))
	secret := envOr("TG_SHARED_SECRET", defaultDevSecret)
	if env == "production" && (secret == defaultDevSecret || len(secret) < 24) {
		log.Fatalf("refusing to boot in production with default or weak TG_SHARED_SECRET (need >= 24 chars)")
	}

	bs := server.NewBattleServer(secret)
	srv := &http.Server{
		Addr:              addr,
		Handler:           bs.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		log.Printf("[tiangongxianzhen-server-battle] shutting down gracefully...")
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
		bs.Shutdown()
	}()

	log.Printf("[tiangongxianzhen-server-battle] listening on %s (env=%s, 20Hz authoritative co-op sim, WSS/WS + CORS + HMAC internal auth)", addr, env)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
