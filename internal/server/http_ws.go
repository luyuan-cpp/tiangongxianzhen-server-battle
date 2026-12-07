package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/sim"
	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/ws"
)

type clientConn struct {
	playerID string
	ws       *ws.Conn
	sendCh   chan []byte
}

type managedRoom struct {
	room    *sim.Room
	mu      sync.Mutex
	clients map[string]*clientConn
	stopCh  chan struct{}
}

type BattleServer struct {
	secret  string
	httpCli *http.Client

	mu    sync.RWMutex
	rooms map[string]*managedRoom
}

func NewBattleServer(secret string) *BattleServer {
	return &BattleServer{
		secret:  secret,
		httpCli: &http.Client{Timeout: 5 * time.Second},
		rooms:   make(map[string]*managedRoom),
	}
}

func (s *BattleServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/internal/rooms", s.handleCreateRoom)
	mux.HandleFunc("/internal/rooms/", s.handleGetRoom)
	mux.HandleFunc("/ws", s.handleWS)
	return corsMiddleware(mux)
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-TG-Platform, X-TG-Ticket, X-TG-Signature")
		w.Header().Set("Access-Control-Max-Age", "86400")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *BattleServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		OK            bool   `json:"ok"`
		Service       string `json:"service"`
		TickHz        int    `json:"tick_hz"`
		CombatBonus   int    `json:"combat_bonus"`
		ActiveRooms   int    `json:"active_rooms"`
		TransportMode string `json:"transport_mode"`
	}{
		OK:            true,
		Service:       "tiangongxianzhen-server-battle",
		TickHz:        20,
		CombatBonus:   0,
		ActiveRooms:   s.roomCount(),
		TransportMode: "wss_ws_only",
	})
}

func (s *BattleServer) roomCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.rooms)
}

func (s *BattleServer) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req protocol.CreateRoomRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	room, err := sim.NewRoom(req, func(cb protocol.SettlementCallback) {
		s.postSettlement(req.PlatformCallbackURL, cb)
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	mr := &managedRoom{
		room:    room,
		clients: make(map[string]*clientConn),
		stopCh:  make(chan struct{}),
	}
	s.mu.Lock()
	s.rooms[room.ID()] = mr
	s.mu.Unlock()

	go s.runRoomLoop(mr)

	writeJSON(w, http.StatusOK, protocol.CreateRoomResponse{
		OK:              true,
		RoomID:          room.ID(),
		RoomCode:        req.RoomCode,
		MapID:           req.MapID,
		WSPath:          "/ws",
		SharedThemeID:   req.SharedThemeID,
		SharedMapSkinID: req.SharedMapSkinID,
		CombatBonus:     0,
	})
}

func (s *BattleServer) handleGetRoom(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimPrefix(r.URL.Path, "/internal/rooms/")
	s.mu.RLock()
	mr, ok := s.rooms[roomID]
	s.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "room not found"})
		return
	}
	writeJSON(w, http.StatusOK, mr.room.Snapshot())
}

func (s *BattleServer) handleWS(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("ticket")
	if token == "" {
		token = r.Header.Get("X-TG-Ticket")
	}
	ticket, err := protocol.VerifyTicket(token, s.secret, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	s.mu.RLock()
	mr, ok := s.rooms[ticket.RoomID]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "room not found", http.StatusNotFound)
		return
	}

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	if err := mr.room.PlayerConnect(ticket); err != nil {
		_ = conn.Close()
		return
	}

	cc := &clientConn{
		playerID: ticket.PlayerID,
		ws:       conn,
		sendCh:   make(chan []byte, 32),
	}
	mr.mu.Lock()
	if old, exists := mr.clients[ticket.PlayerID]; exists {
		close(old.sendCh)
		_ = old.ws.Close()
	}
	mr.clients[ticket.PlayerID] = cc
	mr.mu.Unlock()

	// Send immediate authoritative snapshot on join/reconnect
	s.enqueueSnapshot(cc, mr.room.Snapshot())

	go s.writePump(cc)
	s.readPump(mr, cc)
}

func (s *BattleServer) readPump(mr *managedRoom, cc *clientConn) {
	defer func() {
		mr.room.PlayerDisconnect(cc.playerID)
		mr.mu.Lock()
		if cur, ok := mr.clients[cc.playerID]; ok && cur == cc {
			delete(mr.clients, cc.playerID)
			close(cc.sendCh)
		}
		mr.mu.Unlock()
		_ = cc.ws.Close()
		s.broadcastSnapshot(mr)
	}()

	for {
		_, data, err := cc.ws.ReadMessage()
		if err != nil {
			return
		}
		var msg protocol.ClientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Type == "ping" {
			pong := protocol.ServerSnapshot{
				Type:         "pong",
				RoomID:       mr.room.ID(),
				ServerMs:     time.Now().UnixMilli(),
				EchoClientMs: msg.ClientMs,
				CombatBonus:  0,
			}
			s.enqueueSnapshot(cc, pong)
			continue
		}
		if err := mr.room.HandleMessage(cc.playerID, msg); err != nil {
			errSnap := protocol.ServerSnapshot{
				Type:         "error",
				RoomID:       mr.room.ID(),
				ErrorMessage: err.Error(),
				CombatBonus:  0,
			}
			s.enqueueSnapshot(cc, errSnap)
			continue
		}
		s.broadcastSnapshot(mr)
	}
}

func (s *BattleServer) writePump(cc *clientConn) {
	for msg := range cc.sendCh {
		_ = cc.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := cc.ws.WriteText(msg); err != nil {
			return
		}
	}
}

func (s *BattleServer) enqueueSnapshot(cc *clientConn, snap protocol.ServerSnapshot) {
	b, err := json.Marshal(snap)
	if err != nil {
		return
	}
	select {
	case cc.sendCh <- b:
	default:
	}
}

func (s *BattleServer) broadcastSnapshot(mr *managedRoom) {
	b, err := json.Marshal(mr.room.Snapshot())
	if err != nil {
		return
	}
	mr.mu.Lock()
	defer mr.mu.Unlock()
	for _, cc := range mr.clients {
		select {
		case cc.sendCh <- b:
		default:
		}
	}
}

func (s *BattleServer) runRoomLoop(mr *managedRoom) {
	ticker := time.NewTicker(50 * time.Millisecond) // 20Hz authoritative sim
	defer ticker.Stop()
	subTick := 0
	for {
		select {
		case <-mr.stopCh:
			return
		case <-ticker.C:
			mr.room.Tick(0.05)
			subTick++
			if subTick%2 == 0 { // 10Hz snapshot broadcast
				s.broadcastSnapshot(mr)
			}
			snap := mr.room.Snapshot()
			if snap.Settlement.Settled {
				s.broadcastSnapshot(mr)
				return
			}
		}
	}
}

func (s *BattleServer) postSettlement(callbackURL string, cb protocol.SettlementCallback) {
	if callbackURL == "" {
		return
	}
	body, err := json.Marshal(cb)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, callbackURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TG-Signature", protocol.SignBodyHex(body, s.secret))
	resp, err := s.httpCli.Do(req)
	if err != nil {
		log.Printf("settlement callback failed for room %s: %v", cb.RoomID, err)
		return
	}
	_ = resp.Body.Close()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
