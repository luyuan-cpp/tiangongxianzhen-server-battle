package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luyuan-java/tiangongxianzhen-server-battle/internal/protocol"
	"github.com/luyuan-java/tiangongxianzhen-server-battle/internal/ws"
)

func TestCORSPreflightAndWSReconnectAndSettlement(t *testing.T) {
	secret := "test-secret"
	var cbReceived atomic.Bool
	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cb protocol.SettlementCallback
		if err := json.NewDecoder(r.Body).Decode(&cb); err == nil && cb.CombatBonus == 0 {
			cbReceived.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cbSrv.Close()

	bs := NewBattleServer(secret)
	ts := httptest.NewServer(bs.Handler())
	defer ts.Close()

	// 1. CORS OPTIONS preflight (WebGL / Minigame requirement)
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/internal/rooms", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS failed: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected CORS response: status=%d allow-origin=%q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}

	// 2. Create room
	createBody, _ := json.Marshal(protocol.CreateRoomRequest{
		RoomID:              "room-ws-1",
		RoomCode:            "WS9999",
		Mode:                "standard",
		MaxWaves:            3,
		SharedThemeID:       "theme_spring_wealth_hall",
		PlatformCallbackURL: cbSrv.URL,
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "u1", Nickname: "青云子"},
			{PlayerID: "u2", Nickname: "招财童子"},
		},
	})
	cResp, err := http.Post(ts.URL+"/internal/rooms", "application/json", bytes.NewReader(createBody))
	if err != nil || cResp.StatusCode != http.StatusOK {
		t.Fatalf("create room failed: %v", err)
	}

	// 3. Connect both players over WS, test Ping/Pong, Emote, Disconnect & Reconnect, and Extract settlement
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?ticket="
	t1, _ := protocol.SignTicket(protocol.JoinTicket{RoomID: "room-ws-1", PlayerID: "u1", Nickname: "青云子", ExpiresUnix: time.Now().Add(time.Minute).Unix()}, secret)
	t2, _ := protocol.SignTicket(protocol.JoinTicket{RoomID: "room-ws-1", PlayerID: "u2", Nickname: "招财童子", ExpiresUnix: time.Now().Add(time.Minute).Unix()}, secret)

	c1, err := ws.Dial(wsBase + t1)
	if err != nil {
		t.Fatalf("dial p1: %v", err)
	}
	defer c1.Close()

	c2, err := ws.Dial(wsBase + t2)
	if err != nil {
		t.Fatalf("dial p2: %v", err)
	}

	// Ping / Pong
	pingBytes, _ := json.Marshal(protocol.ClientMessage{Type: "ping", ClientMs: 123456})
	_ = c1.WriteText(pingBytes)
	gotPong := false
	for i := 0; i < 6; i++ {
		_, payload, err := c1.ReadMessage()
		if err != nil {
			t.Fatalf("read p1: %v", err)
		}
		var snap protocol.ServerSnapshot
		if err := json.Unmarshal(payload, &snap); err != nil {
			t.Fatalf("unmarshal p1: %v", err)
		}
		if snap.Type == "pong" && snap.EchoClientMs == 123456 {
			gotPong = true
			break
		}
	}
	if !gotPong {
		t.Fatal("expected pong reply")
	}

	// Disconnect p2 and reconnect with reconnect ticket
	_ = c2.Close()
	time.Sleep(40 * time.Millisecond)
	t2Re, _ := protocol.SignTicket(protocol.JoinTicket{RoomID: "room-ws-1", PlayerID: "u2", Nickname: "招财童子", IsReconnect: true, ExpiresUnix: time.Now().Add(time.Minute).Unix()}, secret)
	c2Re, err := ws.Dial(wsBase + t2Re)
	if err != nil {
		t.Fatalf("reconnect p2: %v", err)
	}
	defer c2Re.Close()

	emoteBytes, _ := json.Marshal(protocol.ClientMessage{Type: "send_emote", EmoteID: "emote_gongxi_facai"})
	_ = c2Re.WriteText(emoteBytes)
	extBytes, _ := json.Marshal(protocol.ClientMessage{Type: "finish_extract"})
	_ = c1.WriteText(extBytes)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !cbReceived.Load() {
		time.Sleep(30 * time.Millisecond)
	}
	if !cbReceived.Load() {
		t.Fatal("expected signed settlement callback to platform server")
	}
}
