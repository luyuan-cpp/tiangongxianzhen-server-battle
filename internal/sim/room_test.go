package sim

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/luyuan-java/tiangongxianzhen-server-battle/internal/protocol"
)

func TestFairplayRejectsCombatBonus(t *testing.T) {
	_, err := NewRoom(protocol.CreateRoomRequest{
		RoomID: "r-bad",
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "p1", Nickname: "Cheater", CombatBonus: 15},
		},
	}, nil)
	if err == nil {
		t.Fatal("expected fairplay rejection when combat_bonus != 0")
	}

	_, err = protocol.SignTicket(protocol.JoinTicket{
		RoomID: "r1", PlayerID: "p1", CombatBonus: 1,
	}, "sec")
	if err == nil {
		t.Fatal("expected SignTicket rejection when combat_bonus != 0")
	}
}

func TestCoopFactoryDefenseSimulationAndSettlement(t *testing.T) {
	var settled atomic.Bool
	var settledVictory atomic.Bool
	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:        "r-coop-1",
		RoomCode:      "TG8888",
		Mode:          "standard",
		MaxWaves:      2,
		Affixes:       []string{"rich_veins"},
		SharedThemeID: "theme_spring_wealth_hall",
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "p1", Nickname: "道友甲", SkinID: "skin_caishen_qdao"},
			{PlayerID: "p2", Nickname: "道友乙", SkinID: "skin_jinyuanbao"},
		},
	}, func(cb protocol.SettlementCallback) {
		if cb.CombatBonus != 0 {
			t.Errorf("settlement combat_bonus must be 0, got %d", cb.CombatBonus)
		}
		settledVictory.Store(cb.Victory)
		settled.Store(true)
	})
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}

	_ = room.PlayerConnect(protocol.JoinTicket{RoomID: "r-coop-1", PlayerID: "p1", Nickname: "道友甲"})
	_ = room.PlayerConnect(protocol.JoinTicket{RoomID: "r-coop-1", PlayerID: "p2", Nickname: "道友乙"})

	// Build regen-projector, force-projector, power-node, and deploy blueprint
	if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "place_block", BlockType: "regen-projector", TileX: 15, TileY: 11}); err != nil {
		t.Fatalf("place regen-projector: %v", err)
	}
	if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "place_block", BlockType: "power-node", TileX: 16, TileY: 11}); err != nil {
		t.Fatalf("place power-node: %v", err)
	}
	if err := room.HandleMessage("p2", protocol.ClientMessage{Type: "place_block", BlockType: "force-projector", TileX: 17, TileY: 11}); err != nil {
		t.Fatalf("place force-projector: %v", err)
	}
	if err := room.HandleMessage("p2", protocol.ClientMessage{Type: "deploy_blueprint", BlueprintID: "twin_duo_bunker", TileX: 13, TileY: 12}); err != nil {
		t.Fatalf("deploy blueprint: %v", err)
	}
	if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "start_wave"}); err != nil {
		t.Fatalf("start_wave: %v", err)
	}

	// Simulate ticks until encounter appears after wave 1
	sawEncounter := false
	sawRegenPulse := false
	for i := 0; i < 900; i++ {
		room.Tick(0.05)
		snap := room.Snapshot()
		for _, b := range snap.Buildings {
			if b.BlockType == "regen-projector" && b.PulseAlpha > 0 {
				sawRegenPulse = true
			}
		}
		if snap.Phase == "encounter" {
			sawEncounter = true
			// Test reroll then choose
			if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "reroll_encounter"}); err != nil {
				t.Fatalf("reroll_encounter failed: %v", err)
			}
			snap = room.Snapshot()
			if err := room.HandleMessage("p2", protocol.ClientMessage{Type: "choose_encounter", ChoiceID: snap.Encounter.Options[0].ID}); err != nil {
				t.Fatalf("choose_encounter failed: %v", err)
			}
			break
		}
	}
	if !sawEncounter {
		t.Fatal("expected encounter phase after wave 1")
	}
	if !sawRegenPulse {
		t.Fatal("expected regen-projector pulse animation state")
	}

	// Simulate wave 2 to victory
	_ = room.HandleMessage("p1", protocol.ClientMessage{Type: "start_wave"})
	for i := 0; i < 1200; i++ {
		room.Tick(0.05)
		if room.Snapshot().Settlement.Settled {
			break
		}
	}
	time.Sleep(30 * time.Millisecond)
	if !settled.Load() || !settledVictory.Load() {
		t.Fatalf("expected settled victory, phase=%s", room.Snapshot().Phase)
	}
}
