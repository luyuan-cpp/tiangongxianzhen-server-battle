package sim

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
)

type stubAdvisor struct {
	delay  time.Duration
	advice TacticAdvice
	err    error
}

func (s *stubAdvisor) Advise(ctx context.Context, summary WaveSummary) (TacticAdvice, error) {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return TacticAdvice{}, ctx.Err()
		}
	}
	if s.err != nil {
		return TacticAdvice{}, s.err
	}
	out := s.advice
	if out.Wave == 0 {
		out.Wave = summary.NextWave
	}
	return out, nil
}

func TestEnemyDirectorStaggeredEchelonsHeatmapAndRoleTargeting(t *testing.T) {
	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:   "ai-director-verify-1",
		RoomCode: "AI0001",
		Mode:     "standard",
		MaxWaves: 4,
		Players:  []protocol.RoomPlayerSeed{{PlayerID: "p1", Nickname: "测试道友"}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}

	// 1. Staggered echelons: t=0 spawns scouts only, remaining arrive over ~3.2s.
	if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "start_wave"}); err != nil {
		t.Fatalf("start_wave failed: %v", err)
	}
	snap0 := room.Snapshot()
	if snap0.AiPersona == "" || snap0.AiTactic == "" || snap0.AiIntentHint == "" {
		t.Fatalf("expected AI persona/tactic/intent in snapshot, got %+v", snap0)
	}
	if len(snap0.Enemies) < 1 || len(snap0.Enemies) >= 4 {
		t.Fatalf("expected staggered echelon 0 scout count in [1..3], got %d", len(snap0.Enemies))
	}

	// Advance 3.6s so all echelons arrive.
	for i := 0; i < 72; i++ {
		room.Tick(0.05)
	}
	if len(room.director.pendingSpawns) != 0 {
		t.Fatalf("expected all staggered echelons spawned after 3.6s, left=%d", len(room.director.pendingSpawns))
	}

	// 2. Combat memory heatmap: stamp a heavy killbox on west lane, verify director adapts away from west.
	room.mu.Lock()
	for i := 0; i < 6; i++ {
		room.director.recordEnemyDamage(8, 12, 80, true)
	}
	avoidedWest := 0
	for trial := 0; trial < 20; trial++ {
		d, b := room.director.laneStats()
		if room.director.chooseLane(d, b, -1, false) != laneWest {
			avoidedWest++
		}
	}
	room.mu.Unlock()
	if avoidedWest < 16 {
		t.Fatalf("expected memory heatmap to strongly avoid west killbox (>=16/20), got %d/20", avoidedWest)
	}

	// 3. Role targeting: wave 3 raider crawler prefers exposed drill over closer copper-wall.
	room.mu.Lock()
	room.wave = 3
	room.director.persona = personaRaider
	wall := room.placeRawBuilding("copper-wall", 22, 12, 0, "p1")
	drill := room.placeRawBuilding("mechanical-drill", 23, 14, 0, "p1")
	crawler := &enemyEnt{
		EnemyState: protocol.EnemyState{ID: 999, UnitType: "crawler", X: 25, Y: 12, HP: 80, MaxHP: 80},
		def:        EnemyCatalog["crawler"],
	}
	drillPicks := 0
	for i := 0; i < 20; i++ {
		chosen := room.chooseEnemyTargetLocked(crawler)
		if chosen != nil && chosen.ID == drill.ID {
			drillPicks++
		}
	}
	_ = wall
	room.mu.Unlock()
	if drillPicks < 12 {
		t.Fatalf("expected wave-3 raider crawler to prefer exposed drill over nearer copper-wall (>=12/20), got %d/20", drillPicks)
	}
}

func TestAsyncWaveGapAdvisorTimeoutStaleAndValid(t *testing.T) {
	// Case A: Valid wave-gap advice is applied cleanly on next wave.
	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:   "ai-advisor-valid",
		MaxWaves: 3,
		Players:  []protocol.RoomPlayerSeed{{PlayerID: "p1", Nickname: "道友"}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}
	room.SetTacticAdvisor(&stubAdvisor{
		delay: 10 * time.Millisecond,
		advice: TacticAdvice{
			Wave:     2,
			TacticID: tacticPincerSplit,
			Lane:     laneNorth,
			HintKey:  "pincer_split",
		},
	})
	room.mu.Lock()
	room.wave = 1
	room.phase = "encounter"
	room.requestAsyncWaveAdviceLocked()
	room.mu.Unlock()

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		room.mu.Lock()
		ready := room.director.pendingAdvice != nil
		room.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	room.mu.Lock()
	room.spawnNextWaveLocked()
	room.mu.Unlock()
	snap := room.Snapshot()
	if snap.AiTactic != tacticPincerSplit || room.director.primaryLane != laneNorth {
		t.Fatalf("expected async advisor tactic=%s lane=%d, got tactic=%s lane=%d", tacticPincerSplit, laneNorth, snap.AiTactic, room.director.primaryLane)
	}

	// Case B: Stale wave advice & invalid enum & error are discarded safely, falling back to local utility.
	room.SetTacticAdvisor(&stubAdvisor{
		delay: 5 * time.Millisecond,
		advice: TacticAdvice{
			Wave:     1, // Stale! Next wave is 3
			TacticID: tacticSiegePush,
			Lane:     laneSouth,
		},
	})
	room.mu.Lock()
	room.phase = "encounter"
	room.requestAsyncWaveAdviceLocked()
	room.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	room.mu.Lock()
	if room.director.pendingAdvice != nil {
		t.Fatal("expected stale-wave advice to be discarded")
	}
	room.mu.Unlock()

	room.SetTacticAdvisor(&stubAdvisor{
		advice: TacticAdvice{Wave: 3, TacticID: "illegal_free_text_injection"},
	})
	room.mu.Lock()
	room.requestAsyncWaveAdviceLocked()
	room.mu.Unlock()
	time.Sleep(25 * time.Millisecond)
	room.mu.Lock()
	if room.director.pendingAdvice != nil {
		t.Fatal("expected invalid enum tactic_id to be rejected")
	}
	room.mu.Unlock()

	room.SetTacticAdvisor(&stubAdvisor{err: errors.New("429 rate limited")})
	room.mu.Lock()
	room.requestAsyncWaveAdviceLocked()
	room.spawnNextWaveLocked()
	room.mu.Unlock()
	if !isValidTacticID(room.Snapshot().AiTactic) {
		t.Fatalf("expected seamless local fallback tactic after advisor error, got %q", room.Snapshot().AiTactic)
	}
}

func TestOptInHumanLikeAITeammate(t *testing.T) {
	// 1. Verify "ai_teammate" affix auto-spawns 1 companion when no explicit bot is seeded.
	affixRoom, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:   "ai-affix-verify",
		MaxWaves: 2,
		Affixes:  []string{"ai_teammate"},
		Players:  []protocol.RoomPlayerSeed{{PlayerID: "h1", Nickname: "单人道友"}},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom affix failed: %v", err)
	}
	if len(affixRoom.Snapshot().Players) != 2 {
		t.Fatalf("expected ai_teammate affix to spawn 1 companion (total 2), got %d", len(affixRoom.Snapshot().Players))
	}

	// 2. Verify explicit IsBot seed (without double-spawning when ai_teammate affix is also present).
	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:   "ai-teammate-verify",
		MaxWaves: 2,
		Affixes:  []string{"rich_veins", "ai_teammate"},
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "h1", Nickname: "人类房主"},
			{PlayerID: "b_guard", Nickname: "青莲护法", IsBot: true, BotPersona: botPersonaGuardian},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}

	snapInit := room.Snapshot()
	if len(snapInit.Players) != 2 {
		t.Fatalf("expected 1 human + 1 explicit bot (no duplicate companion), got %d", len(snapInit.Players))
	}
	botStartX, botStartY := 0.0, 0.0
	for _, p := range snapInit.Players {
		if p.CombatBonus != 0 {
			t.Fatalf("fairplay violation: bot combat_bonus must be 0, got %d", p.CombatBonus)
		}
		if p.PlayerID == "b_guard" {
			if !p.IsBot || !p.Online || p.BotPersona != botPersonaGuardian {
				t.Fatalf("unexpected bot player state: %+v", p)
			}
			botStartX, botStartY = p.X, p.Y
		}
	}

	// Online human politeness: bots must NOT snatch active encounter choice when human is online.
	_ = room.PlayerConnect(protocol.JoinTicket{RoomID: "ai-teammate-verify", PlayerID: "h1", Nickname: "人类房主"})
	room.mu.Lock()
	room.phase = "encounter"
	room.refreshEncounterOptionsLocked()
	room.mu.Unlock()
	for i := 0; i < 70; i++ {
		room.Tick(0.05) // 3.5s
	}
	if !room.Snapshot().Encounter.Active {
		t.Fatal("bot must not auto-pick encounter while human player is online")
	}

	// Disconnect human -> solo bot waits ~2.4s (reading cards) then picks encounter cleanly.
	room.PlayerDisconnect("h1")
	for i := 0; i < 60; i++ {
		room.Tick(0.05)
	}
	if room.Snapshot().Encounter.Active {
		t.Fatal("expected bot to pick encounter after human-like reading delay when no human is online")
	}

	// Verify smooth builder movement + human-paced building (no instant tick-1 teleport).
	movedSmoothly := false
	builtCount := 0
	for i := 0; i < 160; i++ {
		room.Tick(0.05)
		snap := room.Snapshot()
		for _, p := range snap.Players {
			if p.PlayerID == "b_guard" {
				if math.Hypot(p.X-botStartX, p.Y-botStartY) > 0.2 {
					movedSmoothly = true
				}
				builtCount = p.BuiltCount
			}
		}
	}
	if !movedSmoothly || builtCount == 0 {
		t.Fatalf("expected bot teammate to move smoothly and build (moved=%v built=%d)", movedSmoothly, builtCount)
	}
}
