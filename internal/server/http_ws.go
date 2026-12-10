package server

import (
	"bytes"
	"encoding/json"
	"io"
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

	mu     sync.Mutex
	closed bool
}

func (c *clientConn) trySend(b []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	select {
	case c.sendCh <- b:
		return true
	default:
		return false
	}
}

func (c *clientConn) closeOnce() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.sendCh)
	c.mu.Unlock()
	_ = c.ws.Close()
}

type managedRoom struct {
	room       *sim.Room
	mu         sync.Mutex
	clients    map[string]*clientConn
	spectators map[*clientConn]struct{}
	lastActive time.Time
	stopCh     chan struct{}
	stopOnce   sync.Once
}

func (mr *managedRoom) stop() {
	mr.stopOnce.Do(func() {
		close(mr.stopCh)
	})
}

func (mr *managedRoom) touch() {
	mr.mu.Lock()
	mr.lastActive = time.Now()
	mr.mu.Unlock()
}

func (mr *managedRoom) closeAllClients() {
	mr.mu.Lock()
	conns := make([]*clientConn, 0, len(mr.clients))
	for pid, cc := range mr.clients {
		conns = append(conns, cc)
		delete(mr.clients, pid)
	}
	mr.mu.Unlock()
	for _, cc := range conns {
		cc.closeOnce()
	}
}

type BattleServer struct {
	secret       string
	httpCli      *http.Client
	reapGrace    time.Duration
	idleTTL      time.Duration
	retryBackoff time.Duration

	mu    sync.RWMutex
	rooms map[string]*managedRoom
}

func NewBattleServer(secret string) *BattleServer {
	return &BattleServer{
		secret:       secret,
		httpCli:      &http.Client{Timeout: 5 * time.Second},
		reapGrace:    60 * time.Second,
		idleTTL:      10 * time.Minute,
		retryBackoff: 300 * time.Millisecond,
		rooms:        make(map[string]*managedRoom),
	}
}

func (s *BattleServer) SetRoomLifecycleForTest(reapGrace, idleTTL, retryBackoff time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reapGrace > 0 {
		s.reapGrace = reapGrace
	}
	if idleTTL > 0 {
		s.idleTTL = idleTTL
	}
	if retryBackoff > 0 {
		s.retryBackoff = retryBackoff
	}
}

func (s *BattleServer) Shutdown() {
	s.mu.Lock()
	rooms := make([]*managedRoom, 0, len(s.rooms))
	for id, mr := range s.rooms {
		rooms = append(rooms, mr)
		delete(s.rooms, id)
	}
	s.mu.Unlock()
	for _, mr := range rooms {
		mr.stop()
		mr.closeAllClients()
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
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !protocol.VerifyBodyHex(body, r.Header.Get("X-TG-Signature"), s.secret) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid X-TG-Signature"})
		return
	}
	var req protocol.CreateRoomRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	room, err := sim.NewRoom(req, func(cb protocol.SettlementCallback) {
		go s.postSettlement(req.PlatformCallbackURL, cb)
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	mr := &managedRoom{
		room:       room,
		clients:    make(map[string]*clientConn),
		spectators: make(map[*clientConn]struct{}),
		lastActive: time.Now(),
		stopCh:     make(chan struct{}),
	}
	s.mu.Lock()
	old, exists := s.rooms[room.ID()]
	if !exists && len(s.rooms) >= 1024 {
		s.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "room capacity reached"})
		return
	}
	if exists {
		old.stop()
		old.closeAllClients()
	}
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
	if !protocol.VerifyBodyHex([]byte(roomID), r.Header.Get("X-TG-Signature"), s.secret) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid X-TG-Signature"})
		return
	}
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
	if ticket.IsSpectator {
		cc := &clientConn{
			playerID: ticket.PlayerID,
			ws:       conn,
			sendCh:   make(chan []byte, 32),
		}
		mr.mu.Lock()
		if mr.spectators == nil {
			mr.spectators = make(map[*clientConn]struct{})
		}
		mr.spectators[cc] = struct{}{}
		specCount := len(mr.spectators)
		mr.lastActive = time.Now()
		mr.mu.Unlock()
		mr.room.SetSpectatorCount(specCount)

		s.enqueueSnapshot(cc, mr.room.Snapshot())
		go s.writePump(cc)
		s.readSpectatorPump(mr, cc, ticket)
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
	old := mr.clients[ticket.PlayerID]
	mr.clients[ticket.PlayerID] = cc
	mr.lastActive = time.Now()
	mr.mu.Unlock()
	if old != nil {
		old.closeOnce()
	}

	// Send immediate authoritative snapshot on join/reconnect
	s.enqueueSnapshot(cc, mr.room.Snapshot())

	go s.writePump(cc)
	s.readPump(mr, cc)
}

func (s *BattleServer) readSpectatorPump(mr *managedRoom, cc *clientConn, ticket protocol.JoinTicket) {
	defer func() {
		mr.mu.Lock()
		delete(mr.spectators, cc)
		specCount := len(mr.spectators)
		mr.mu.Unlock()
		mr.room.SetSpectatorCount(specCount)
		cc.closeOnce()
		s.broadcastSnapshot(mr)
	}()

	winStart := time.Now()
	msgCount := 0
	for {
		_ = cc.ws.SetReadDeadline(time.Now().Add(35 * time.Second))
		_, data, err := cc.ws.ReadMessage()
		if err != nil {
			return
		}
		if now := time.Now(); now.Sub(winStart) >= time.Second {
			winStart = now
			msgCount = 0
		}
		msgCount++
		if msgCount > 20 {
			continue
		}
		var msg protocol.ClientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Type == "ping" {
			s.enqueueSnapshot(cc, protocol.ServerSnapshot{
				Type: "pong", RoomID: mr.room.ID(), ServerMs: time.Now().UnixMilli(), EchoClientMs: msg.ClientMs,
			})
			continue
		}
		if err := mr.room.HandleSpectatorMessage(ticket, msg); err != nil {
			s.enqueueSnapshot(cc, protocol.ServerSnapshot{
				Type: "error", RoomID: mr.room.ID(), ErrorMessage: err.Error(),
			})
			continue
		}
		s.broadcastSnapshot(mr)
	}
}

func (s *BattleServer) readPump(mr *managedRoom, cc *clientConn) {
	defer func() {
		mr.mu.Lock()
		isCurrent := mr.clients[cc.playerID] == cc
		if isCurrent {
			delete(mr.clients, cc.playerID)
			mr.lastActive = time.Now()
		}
		mr.mu.Unlock()
		if isCurrent {
			mr.room.PlayerDisconnect(cc.playerID)
		}
		cc.closeOnce()
		s.broadcastSnapshot(mr)
	}()

	winStart := time.Now()
	msgCount := 0
	for {
		_ = cc.ws.SetReadDeadline(time.Now().Add(35 * time.Second))
		_, data, err := cc.ws.ReadMessage()
		if err != nil {
			return
		}
		if now := time.Now(); now.Sub(winStart) >= time.Second {
			winStart = now
			msgCount = 0
		}
		msgCount++
		if msgCount > 45 {
			continue
		}
		mr.touch()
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
		if msg.Type != "move_builder" {
			s.broadcastSnapshot(mr)
		}
	}
}

func (s *BattleServer) writePump(cc *clientConn) {
	for msg := range cc.sendCh {
		_ = cc.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := cc.ws.WriteText(msg); err != nil {
			cc.closeOnce()
			return
		}
	}
}

func (s *BattleServer) enqueueSnapshot(cc *clientConn, snap protocol.ServerSnapshot) {
	b, err := json.Marshal(snap)
	if err != nil {
		return
	}
	cc.trySend(b)
}

func (s *BattleServer) broadcastSnapshot(mr *managedRoom) {
	b, err := json.Marshal(mr.room.Snapshot())
	if err != nil {
		return
	}
	mr.mu.Lock()
	conns := make([]*clientConn, 0, len(mr.clients))
	for _, cc := range mr.clients {
		conns = append(conns, cc)
	}
	mr.mu.Unlock()
	for _, cc := range conns {
		cc.trySend(b)
	}
}

func (s *BattleServer) reapRoom(mr *managedRoom) {
	s.mu.Lock()
	if cur, ok := s.rooms[mr.room.ID()]; ok && cur == mr {
		delete(s.rooms, mr.room.ID())
	}
	s.mu.Unlock()
	mr.stop()
	mr.closeAllClients()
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
				s.mu.RLock()
				grace := s.reapGrace
				s.mu.RUnlock()
				timer := time.NewTimer(grace)
				select {
				case <-mr.stopCh:
					timer.Stop()
				case <-timer.C:
					s.reapRoom(mr)
				}
				return
			}
			// Reap abandoned rooms with 0 connected players after idleTTL
			if subTick%20 == 0 {
				s.mu.RLock()
				ttl := s.idleTTL
				s.mu.RUnlock()
				mr.mu.Lock()
				emptyIdle := len(mr.clients) == 0 && time.Since(mr.lastActive) >= ttl
				mr.mu.Unlock()
				if emptyIdle {
					s.reapRoom(mr)
					return
				}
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
	sig := protocol.SignBodyHex(body, s.secret)
	s.mu.RLock()
	baseBackoff := s.retryBackoff
	s.mu.RUnlock()

	waits := []time.Duration{0, baseBackoff, baseBackoff * 3}
	for attempt, wait := range waits {
		if wait > 0 {
			time.Sleep(wait)
		}
		req, err := http.NewRequest(http.MethodPost, callbackURL, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-TG-Signature", sig)
		resp, err := s.httpCli.Do(req)
		if err != nil {
			log.Printf("settlement callback attempt %d failed for room %s: %v", attempt+1, cb.RoomID, err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return
		}
		log.Printf("settlement callback attempt %d returned %d for room %s", attempt+1, resp.StatusCode, cb.RoomID)
		if resp.StatusCode < 500 {
			return // Client/auth/fairplay rejection should not be retried blindly
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
