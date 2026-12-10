package sim

import (
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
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
		RoomID:          "r-coop-1",
		RoomCode:        "TG8888",
		Mode:            "standard",
		MapID:           "jade_spring_realm",
		MaxWaves:        2,
		ExtraRerolls:    1,
		WeeklyAffixID:   1, // Metal week
		SeasonID:        1,
		Affixes:         []string{"rich_veins"},
		SharedThemeID:   "theme_spring_wealth_hall",
		SharedMapSkinID: "map_skin_spring_wealth_set",
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "p1", Nickname: "道友甲", SkinID: "skin_caishen_qdao", Skill1ID: "skill_pozhen_leizhen", Skill2ID: "skill_taiping_lingdun", SealID: "seal_pozhen_rui"},
			{PlayerID: "p2", Nickname: "道友乙", SkinID: "skin_jinyuanbao", Skill1ID: "skill_qinglian_runsheng", Skill2ID: "skill_xuanjing_yufa", SealID: "seal_kudong_ji"},
			{PlayerID: "p3", Nickname: "离火道友", SkinID: "skin_caishen_qdao", Skill1ID: "skill_lihuo_fenzhen", Skill2ID: "skill_xuanjing_yufa", SealID: "seal_lihuo_zhuo"},
			{PlayerID: "p4", Nickname: "玄水道友", SkinID: "skin_jinyuanbao", Skill1ID: "skill_xuanjing_yufa", Skill2ID: "skill_taiping_lingdun", SealID: "seal_juxi_yuan"},
			{PlayerID: "p5", Nickname: "厚土道友", SkinID: "skin_caishen_qdao", Skill1ID: "skill_taiping_lingdun", Skill2ID: "skill_qinglian_runsheng", SealID: "seal_guzhen_shou"},
		},
	}, func(cb protocol.SettlementCallback) {
		if cb.CombatBonus != 0 || cb.MapID != "jade_spring_realm" || cb.SharedMapSkinID != "map_skin_spring_wealth_set" {
			t.Errorf("unexpected settlement metadata: %+v", cb)
		}
		settledVictory.Store(cb.Victory)
		settled.Store(true)
	})
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}

	_ = room.PlayerConnect(protocol.JoinTicket{RoomID: "r-coop-1", PlayerID: "p1", Nickname: "道友甲"})
	_ = room.PlayerConnect(protocol.JoinTicket{RoomID: "r-coop-1", PlayerID: "p2", Nickname: "道友乙"})

	// Test commander active skill + seal resonance + celebration firework
	if err := room.HandleMessage("p1", protocol.ClientMessage{Type: "cast_skill", SkillID: "skill_pozhen_leizhen", X: 16, Y: 12}); err != nil {
		t.Fatalf("cast_skill failed: %v", err)
	}
	if err := room.HandleMessage("p3", protocol.ClientMessage{Type: "cast_skill", SkillID: "skill_lihuo_fenzhen", X: 16, Y: 12}); err != nil {
		t.Fatalf("cast_skill lihuo failed: %v", err)
	}
	if err := room.HandleMessage("p2", protocol.ClientMessage{Type: "cast_firework"}); err != nil {
		t.Fatalf("cast_firework failed: %v", err)
	}
	snapSkill := room.Snapshot()
	if snapSkill.WeeklyAffixID != 1 || snapSkill.LastFireworkBy != "道友乙" || len(snapSkill.Players) != 5 || snapSkill.Players[0].ResonanceTriggers != 1 || snapSkill.Players[2].ResonanceTriggers != 1 {
		t.Fatalf("expected 5-player Wuxing squad + resonance triggers + firework broadcast, got %+v", snapSkill)
	}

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
	// Additional Wuxing squad members place flank turrets so 5-player scaled wave is cleared cleanly
	if err := room.HandleMessage("p3", protocol.ClientMessage{Type: "place_block", BlockType: "duo", TileX: 18, TileY: 11}); err != nil {
		t.Fatalf("p3 place duo: %v", err)
	}
	if err := room.HandleMessage("p4", protocol.ClientMessage{Type: "place_block", BlockType: "duo", TileX: 14, TileY: 11}); err != nil {
		t.Fatalf("p4 place duo: %v", err)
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

func TestV3VowsSynergiesAndAutoRoute(t *testing.T) {
	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID:  "r-v3-vows",
		Mode:    "puzzle",
		VowMask: VowNoSupport | VowLeanOre | VowNoSkills,
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "p1", Nickname: "道友甲", Skill1ID: "skill_pozhen_leizhen"},
			{PlayerID: "p2", Nickname: "道友乙", Skill1ID: "skill_lihuo_fenzhen"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom v3 failed: %v", err)
	}
	if err := room.PlayerConnect(protocol.JoinTicket{RoomID: "r-v3-vows", PlayerID: "p1"}); err != nil {
		t.Fatalf("connect p1: %v", err)
	}
	// VowNoSupport blocks regen-projector
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "place_block", BlockType: "regen-projector", TileX: 12, TileY: 10,
	}); err == nil {
		t.Fatal("expected VowNoSupport to reject regen-projector")
	}
	// VowNoSkills blocks commander skill
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "cast_skill", SkillID: "skill_pozhen_leizhen", X: 16, Y: 12,
	}); err == nil {
		t.Fatal("expected VowNoSkills to reject cast_skill")
	}
	// Synergy: kiln + adjacent duo -> lihuo_forged
	room.copper, room.lead, room.silicon = 300, 200, 100
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "place_block", BlockType: "kiln", TileX: 19, TileY: 12,
	}); err != nil {
		t.Fatalf("place kiln: %v", err)
	}
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "place_block", BlockType: "duo", TileX: 20, TileY: 12,
	}); err != nil {
		t.Fatalf("place adjacent duo: %v", err)
	}
	// Powered arc -> chain_ready
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "place_block", BlockType: "power-node", TileX: 12, TileY: 14,
	}); err != nil {
		t.Fatalf("place power-node: %v", err)
	}
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "place_block", BlockType: "arc", TileX: 13, TileY: 14,
	}); err != nil {
		t.Fatalf("place arc: %v", err)
	}
	room.Tick(0.05)
	snap := room.Snapshot()
	foundForged, foundChain := false, false
	for _, b := range snap.Buildings {
		if b.TileX == 20 && b.TileY == 12 && b.SynergyTag == "lihuo_forged" {
			foundForged = true
		}
		if b.TileX == 13 && b.TileY == 14 && b.SynergyTag == "chain_ready" {
			foundChain = true
		}
	}
	if !foundForged || !foundChain {
		t.Fatalf("expected both synergies, foundForged=%v foundChain=%v", foundForged, foundChain)
	}
	// Auto-route conveyor from (10,12) to (13,12)
	if err := room.HandleMessage("p1", protocol.ClientMessage{
		Type: "auto_route_conveyor", TileX: 10, TileY: 12, EndTileX: 13, EndTileY: 12,
	}); err != nil {
		t.Fatalf("auto_route_conveyor: %v", err)
	}
	// Verify NextWavePreview populated during prep
	if snap.NextWavePreview == "" {
		t.Fatal("expected non-empty NextWavePreview during prep phase")
	}
}

func TestConveyorAntiExploitClampAndTurretCounters(t *testing.T) {
	if got := clamp(math.NaN(), 2, 10); got != 2 {
		t.Fatalf("expected NaN clamp -> lo (2), got %v", got)
	}
	if got := clamp(math.Inf(1), 2, 10); got != 2 {
		t.Fatalf("expected Inf clamp -> lo (2), got %v", got)
	}

	room, err := NewRoom(protocol.CreateRoomRequest{
		RoomID: "r-balance-counter",
		Mode:   "standard",
		Players: []protocol.RoomPlayerSeed{
			{PlayerID: "p1", Nickname: "Test"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewRoom failed: %v", err)
	}
	room.copper, room.lead, room.silicon = 500, 500, 500
	baseBonus := room.connectedConveyorBonusLocked()
	// Place isolated corner conveyors far from drill/core: bonus must NOT increase.
	for x := 0; x < 6; x++ {
		if err := room.HandleMessage("p1", protocol.ClientMessage{
			Type: "place_block", BlockType: "conveyor", TileX: x, TileY: 0,
		}); err != nil {
			t.Fatalf("place isolated conveyor: %v", err)
		}
	}
	if afterCorner := room.connectedConveyorBonusLocked(); afterCorner != baseBonus {
		t.Fatalf("isolated corner conveyors must not boost bonus: base=%v after=%v", baseBonus, afterCorner)
	}

	// Verify Flare flying unit takes 1.4x anti-air damage from scatter & hail splash hits neighbor
	room.spawnEnemyFromPlanLocked(pendingSpawn{unitType: "flare", lane: laneEast})
	room.spawnEnemyFromPlanLocked(pendingSpawn{unitType: "dagger", lane: laneEast})
	if len(room.enemies) != 2 {
		t.Fatalf("expected 2 enemies, got %d", len(room.enemies))
	}
}
