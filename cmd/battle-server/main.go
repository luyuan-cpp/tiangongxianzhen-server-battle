package main

import (
	"log"
	"net/http"
	"os"

	"github.com/luyuan-java/tiangongxianzhen-server-battle/internal/server"
)

func main() {
	addr := envOr("TG_BATTLE_ADDR", ":19200")
	secret := envOr("TG_SHARED_SECRET", "tg-dev-shared-secret-change-in-prod")
	bs := server.NewBattleServer(secret)
	log.Printf("[tiangongxianzhen-server-battle] listening on %s (20Hz authoritative co-op sim, WSS/WS + CORS)", addr)
	if err := http.ListenAndServe(addr, bs.Handler()); err != nil {
		log.Fatal(err)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
