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

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/ws"
)

func signedCreateRoom(t *testing.T, url, secret string, req protocol.CreateRoomRequest) *http.Response {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal create room: %v", err)
	}
	httpReq, err := http.NewRequest(http.MethodPost, url+"/internal/rooms", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-TG-Signature", protocol.SignBodyHex(body, secret))
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("post create room: %v", err)
	}
	return resp
}

func TestCORSPreflightAuthReconnectRetryAndReap(t *testing.T) {
	secret := "test-secret-for-unit-tests-2026"
	var cbAttempts atomic.Int32
	var cbAccepted atomic.Bool
	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cbAttempts.Add(1)
		// Fail first two attempts with 503 to verify settlement retry
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var cb protocol.SettlementCallback
		if err := json.NewDecoder(r.Body).Decode(&cb); err == nil && cb.CombatBonus == 0 {
			cbAccepted.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cbSrv.Close()

	bs := NewBattleServer(secret)
	bs.SetRoomLifecycleForTest(120*time.Millisecond, 5*time.Second, 20*time.Millisecond)
	defer bs.Shutdown()

	ts := httptest.NewServer(bs.Handler())
	defer ts.Close()

	// 1. CORS OPTIONS preflight (WebGL / Minigame requirement)
	optReq, _ := http.NewRequest(http.MethodOptions, ts.URL+"/internal/rooms", nil)
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("OPTIONS failed: %v", err)
	}
	_ = optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent || optResp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected CORS response: status=%d allow-origin=%q", optResp.StatusCode, optResp.Header.Get("Access-Control-Allow-Origin"))
	}

	// 2. Unsigned / forged /internal/rooms MUST be rejected with 401
	unauthResp, err := http.Post(ts.URL+"/internal/rooms", "application/json", strings.NewReader(`{"room_id":"hack"}`))
	if err != nil {
		t.Fatalf("unsigned POST failed: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned /internal/rooms, got %d", unauthResp.StatusCode)
	}

	// 3. Signed room creation succeeds
	cResp := signedCreateRoom(t, ts.URL, secret, protocol.CreateRoomRequest{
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
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("signed create room failed: status=%d", cResp.StatusCode)
	}

	// 4. Connect both players over WS, test Ping/Pong, rapid overlapping reconnects (no closed-channel panic)
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws?ticket="
	t1, _ := protocol.SignTicket(protocol.JoinTicket{RoomID: "room-ws-1", PlayerID: "u1", Nickname: "青云子", ExpiresUnix: time.Now().Add(time.Minute).Unix()}, secret)
	t2, _ := protocol.SignTicket(protocol.JoinTicket{RoomID: "room-ws-1", PlayerID: "u2", Nickname: "招财童子", ExpiresUnix: time.Now().Add(time.Minute).Unix()}, secret)

	c1, err := ws.Dial(wsBase + t1)
	if err != nil {
		t.Fatalf("dial p1: %v", err)
	}
	defer c1.Close()

	// Overlapping rapid reconnect storm for p2 while room is broadcasting 10Hz snapshots
	var lastC2 *ws.Conn
	for i := 0; i < 6; i++ {
		tk, _ := protocol.SignTicket(protocol.JoinTicket{
			RoomID: "room-ws-1", PlayerID: "u2", Nickname: "招财童子",
			IsReconnect: i > 0, ExpiresUnix: time.Now().Add(time.Minute).Unix(),
		}, secret)
		conn, err := ws.Dial(wsBase + tk)
		if err != nil {
			t.Fatalf("rapid reconnect %d failed: %v", i, err)
		}
		if lastC2 != nil {
			_ = lastC2.Close()
		}
		lastC2 = conn
	}
	_ = t2
	defer lastC2.Close()

	// Ping / Pong
	pingBytes, _ := json.Marshal(protocol.ClientMessage{Type: "ping", ClientMs: 123456})
	_ = c1.WriteText(pingBytes)
	gotPong := false
	for i := 0; i < 12; i++ {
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

	// Emote + Extract settlement
	emoteBytes, _ := json.Marshal(protocol.ClientMessage{Type: "send_emote", EmoteID: "emote_gongxi_facai"})
	_ = lastC2.WriteText(emoteBytes)
	extBytes, _ := json.Marshal(protocol.ClientMessage{Type: "finish_extract"})
	_ = c1.WriteText(extBytes)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !cbAccepted.Load() {
		time.Sleep(25 * time.Millisecond)
	}
	if !cbAccepted.Load() || cbAttempts.Load() != 3 {
		t.Fatalf("expected settlement retry to succeed on 3rd attempt, accepted=%v attempts=%d", cbAccepted.Load(), cbAttempts.Load())
	}

	// 5. Verify settled room is reaped cleanly after reapGrace (no memory/goroutine leak)
	reapDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(reapDeadline) && bs.roomCount() > 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if bs.roomCount() != 0 {
		t.Fatalf("expected settled room to be reaped, active rooms=%d", bs.roomCount())
	}
}
