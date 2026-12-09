package sim

import (
	"math"
	"math/rand"
	"sort"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
)

const (
	botPersonaMiner    = "miner"
	botPersonaGuardian = "guardian"
	botPersonaGunner   = "gunner"

	botStateIdle  = 0
	botStateMove  = 1
	botStatePause = 2

	botMoveSpeed = 5.5
)

type botBrain struct {
	playerID       string
	persona        string
	rng            *rand.Rand
	state          int
	thinkTimer     float64
	commitTimer    float64
	pauseTimer     float64
	emoteCD        float64
	encounterDelay float64
	goalBlock      string
	goalX          int
	goalY          int
	lastThreatLane int
	celebratedWave int
}

func defaultBotLoadout(persona string) (skill1, skill2, seal, nickname string) {
	switch persona {
	case botPersonaMiner:
		return "skill_xuanjing_yufa", "skill_taiping_lingdun", "seal_juxi_yuan", "灵矿道童"
	case botPersonaGuardian:
		return "skill_qinglian_runsheng", "skill_taiping_lingdun", "seal_kudong_ji", "青莲护法"
	default:
		return "skill_pozhen_leizhen", "skill_lihuo_fenzhen", "seal_pozhen_rui", "天工灵童"
	}
}

func normalizeBotPersona(p string, rng *rand.Rand) string {
	switch p {
	case botPersonaMiner, botPersonaGuardian, botPersonaGunner:
		return p
	default:
		all := []string{botPersonaGunner, botPersonaGuardian, botPersonaMiner}
		return all[rng.Intn(len(all))]
	}
}

func newBotBrain(roomID, playerID, persona string) *botBrain {
	rng := rand.New(rand.NewSource(fnv64(roomID + ":" + playerID)))
	p := normalizeBotPersona(persona, rng)
	return &botBrain{
		playerID:       playerID,
		persona:        p,
		rng:            rng,
		state:          botStateIdle,
		thinkTimer:     0.5 + rng.Float64()*0.4,
		emoteCD:        3.0,
		lastThreatLane: -1,
	}
}

func (r *Room) stepBotTeammatesLocked(dt float64) {
	if len(r.botBrains) == 0 {
		return
	}
	ids := make([]string, 0, len(r.botBrains))
	for pid := range r.botBrains {
		ids = append(ids, pid)
	}
	sort.Strings(ids)
	for _, pid := range ids {
		r.stepSingleBotLocked(r.botBrains[pid], dt)
	}
}

func (r *Room) hasOnlineHumanLocked() bool {
	for _, p := range r.players {
		if !p.IsBot && p.Online {
			return true
		}
	}
	return false
}

func (r *Room) botSendEmoteLocked(b *botBrain, p *protocol.PlayerState, emoteID string) {
	if b.emoteCD > 0 {
		return
	}
	b.emoteCD = 12.0 + b.rng.Float64()*6.0
	r.lastEmote = protocol.EmoteBroadcast{
		PlayerID: p.PlayerID,
		Nickname: p.Nickname,
		EmoteID:  emoteID,
		Tick:     r.tick,
	}
}

func (r *Room) stepSingleBotLocked(b *botBrain, dt float64) {
	p, ok := r.players[b.playerID]
	if !ok || !p.IsBot {
		return
	}
	if b.emoteCD > 0 {
		b.emoteCD = math.Max(0, b.emoteCD-dt)
	}
	if b.thinkTimer > 0 {
		b.thinkTimer -= dt
	}
	if b.commitTimer > 0 {
		b.commitTimer -= dt
	}

	// Track only actually observed active enemies (never peek unspawned waves).
	if len(r.enemies) > 0 {
		var nearest *enemyEnt
		bestD := 1e9
		for _, e := range r.enemies {
			d := dist(e.X, e.Y, float64(CoreTileX), float64(CoreTileY))
			if d < bestD {
				bestD = d
				nearest = e
			}
		}
		if nearest != nil {
			b.lastThreatLane = laneOf(nearest.X, nearest.Y)
		}
	}

	// Wave-clear celebration (social micro-action).
	if r.phase == "encounter" && r.wave > 0 && b.celebratedWave < r.wave {
		b.celebratedWave = r.wave
		r.botSendEmoteLocked(b, p, "emote_gongxi_facai")
		if r.wave%5 == 0 {
			r.lastFireworkBy = p.Nickname
		}
	}

	// Encounter politeness: never snatch choices from online humans; if solo-bot, pause ~2.4s like reading cards.
	if r.phase == "encounter" && r.encounter.Active {
		if !r.hasOnlineHumanLocked() && len(r.encounter.Options) > 0 {
			b.encounterDelay += dt
			if b.encounterDelay >= 2.4 {
				b.encounterDelay = 0
				choice := r.pickBotEncounterChoiceLocked(b)
				_ = r.applyEncounterLocked(choice)
			}
		}
		return
	}
	b.encounterDelay = 0

	// 1. Human-paced skill casting (low frequency think + realistic trigger threshold).
	if b.thinkTimer <= 0 {
		b.thinkTimer = 0.65 + b.rng.Float64()*0.35
		if r.tryBotCastSkillLocked(b, p) {
			return
		}
	}

	// 2. Single-focus builder FSM: idle -> move_builder -> human pause -> place_block.
	switch b.state {
	case botStateMove:
		if _, occupied := r.occupied[[2]int{b.goalX, b.goalY}]; occupied || b.commitTimer <= 0 {
			b.state = botStateIdle
			return
		}
		dx := float64(b.goalX) - p.X
		dy := float64(b.goalY) - p.Y
		d := math.Hypot(dx, dy)
		if d <= 1.25 {
			b.state = botStatePause
			b.pauseTimer = 0.35 + b.rng.Float64()*0.35
			return
		}
		step := math.Min(d, botMoveSpeed*dt)
		p.X = clamp(p.X+(dx/d)*step, 0, float64(GridWidth-1))
		p.Y = clamp(p.Y+(dy/d)*step, 0, float64(GridHeight-1))

	case botStatePause:
		b.pauseTimer -= dt
		if b.pauseTimer > 0 {
			return
		}
		if err := r.placeBlockLocked(p, b.goalBlock, b.goalX, b.goalY, 0); err != nil {
			if r.phase == "wave" && r.copper < 35 {
				r.botSendEmoteLocked(b, p, "emote_need_ore")
			}
		}
		b.state = botStateIdle

	default: // botStateIdle
		if b.commitTimer > 0 {
			return
		}
		blockType, gx, gy, ok := r.planBotBuildLocked(b)
		if !ok {
			b.commitTimer = 1.2
			return
		}
		b.goalBlock = blockType
		b.goalX = gx
		b.goalY = gy
		b.state = botStateMove
		b.commitTimer = 4.0 + b.rng.Float64()*1.5
	}
}

func (r *Room) tryBotCastSkillLocked(b *botBrain, p *protocol.PlayerState) bool {
	tryOne := func(skillID string, cd float64) bool {
		if cd > 0 || skillID == "" {
			return false
		}
		switch skillID {
		case "skill_pozhen_leizhen", "skill_lihuo_fenzhen":
			// Wait for enemies to cluster (>=2 within 6.5 radius) instead of firing on cooldown at a single scout.
			bestCount := 0
			var bestX, bestY float64
			for _, e := range r.enemies {
				cnt := 0
				for _, other := range r.enemies {
					if dist(e.X, e.Y, other.X, other.Y) <= 6.5 {
						cnt++
					}
				}
				if cnt > bestCount {
					bestCount = cnt
					bestX, bestY = e.X, e.Y
				}
			}
			minCluster := 2
			if len(r.enemies) >= 4 {
				minCluster = 3
			}
			if bestCount >= minCluster {
				if err := r.castCommanderSkillLocked(p, skillID, bestX, bestY); err == nil {
					if p.ResonanceTriggers > 0 {
						r.botSendEmoteLocked(b, p, "emote_dao_saved")
					}
					return true
				}
			}
		case "skill_taiping_lingdun":
			// Trigger only when core is threatened or buildings took real damage (<75% core or enemies near core).
			threatNear := false
			for _, e := range r.enemies {
				if dist(e.X, e.Y, float64(CoreTileX), float64(CoreTileY)) <= 6.5 {
					threatNear = true
					break
				}
			}
			if r.tempCoreShield < 40 && (r.coreHP*100 < r.coreMaxHP*75 || threatNear) {
				if err := r.castCommanderSkillLocked(p, skillID, float64(CoreTileX), float64(CoreTileY)); err == nil {
					r.botSendEmoteLocked(b, p, "emote_dao_saved")
					return true
				}
			}
		case "skill_qinglian_runsheng":
			var worst *buildingEnt
			worstRatio := 0.65
			for _, bld := range r.buildings {
				ratio := float64(bld.HP) / math.Max(1, float64(bld.MaxHP))
				if ratio < worstRatio {
					worstRatio = ratio
					worst = bld
				}
			}
			if worst != nil {
				if err := r.castCommanderSkillLocked(p, skillID, float64(worst.TileX), float64(worst.TileY)); err == nil {
					r.botSendEmoteLocked(b, p, "emote_dao_saved")
					return true
				}
			}
		case "skill_xuanjing_yufa":
			if r.phase == "wave" && len(r.enemies) >= 2 && r.overclockTimer <= 0.5 {
				return r.castCommanderSkillLocked(p, skillID, float64(CoreTileX), float64(CoreTileY)) == nil
			}
		}
		return false
	}

	if tryOne(p.Skill1ID, p.Skill1CD) {
		return true
	}
	return tryOne(p.Skill2ID, p.Skill2CD)
}

func (r *Room) planBotBuildLocked(b *botBrain) (blockType string, tx, ty int, ok bool) {
	// Keep a polite copper reserve when humans are online unless the core is actively hurt.
	reserveCopper := 45
	if !r.hasOnlineHumanLocked() || r.coreHP < r.coreMaxHP-100 {
		reserveCopper = 0
	}
	canAfford := func(bt string) bool {
		def := BlockCatalog[bt]
		cCost := int(math.Round(float64(def.CopperCost) * r.costDiscount))
		lCost := int(math.Round(float64(def.LeadCost) * r.costDiscount))
		return r.copper-cCost >= reserveCopper && r.lead >= lCost
	}

	drills, turrets, walls, regens, powers := 0, 0, 0, 0, 0
	for _, bld := range r.buildings {
		def := BlockCatalog[bld.BlockType]
		switch {
		case def.IsDrill:
			drills++
		case def.Damage > 0:
			turrets++
		case bld.BlockType == "copper-wall":
			walls++
		case def.IsRegen:
			regens++
		case def.IsPowerNode:
			powers++
		}
	}

	// Score candidate build intents by persona + live board needs (not omniscient).
	type intent struct {
		block string
		score float64
		outer bool
	}
	cands := []intent{
		{block: "duo", score: 1.4, outer: true},
		{block: "copper-wall", score: 1.0, outer: true},
		{block: "mechanical-drill", score: 1.0, outer: false},
		{block: "power-node", score: 0.7, outer: false},
		{block: "regen-projector", score: 0.7, outer: false},
		{block: "arc", score: 0.9, outer: true},
	}

	for i := range cands {
		c := &cands[i]
		switch b.persona {
		case botPersonaMiner:
			if c.block == "mechanical-drill" && drills < 4 {
				c.score += 1.4
			}
			if c.block == "power-node" && powers < 2 {
				c.score += 0.9
			}
		case botPersonaGuardian:
			if c.block == "regen-projector" && regens < 2 {
				c.score += 1.5
			}
			if c.block == "copper-wall" && walls < 6 {
				c.score += 1.1
			}
		case botPersonaGunner:
			if (c.block == "duo" || c.block == "arc") && turrets < 6 {
				c.score += 1.4
			}
		}
		if r.phase == "wave" && c.outer {
			c.score += 0.6
		}
		if !canAfford(c.block) {
			c.score = -100
		}
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].block < cands[j].block
	})
	if cands[0].score <= 0 {
		return "", 0, 0, false
	}

	// Pick from top 2 affordable intents with slight human variety.
	chosen := cands[0]
	if len(cands) > 1 && cands[1].score > 0 && cands[0].score-cands[1].score < 0.45 && b.rng.Float64() < 0.35 {
		chosen = cands[1]
	}

	lane := b.lastThreatLane
	if lane < 0 {
		lane = b.rng.Intn(4)
	}
	tx, ty, found := r.findTileNearCoreForLaneLocked(lane, chosen.outer, b.rng)
	if !found {
		return "", 0, 0, false
	}
	return chosen.block, tx, ty, true
}

func (r *Room) findTileNearCoreForLaneLocked(lane int, outer bool, rng *rand.Rand) (int, int, bool) {
	dirX, dirY := 0, 0
	switch lane {
	case laneWest:
		dirX = -1
	case laneEast:
		dirX = 1
	case laneNorth:
		dirY = 1
	default:
		dirY = -1
	}
	baseDist := 2
	if outer {
		baseDist = 3
	}
	// Try a few slightly jittered candidate tiles (feels like human placement rather than rigid symmetry).
	for attempt := 0; attempt < 10; attempt++ {
		spread := rng.Intn(5) - 2
		depth := baseDist + rng.Intn(2)
		var tx, ty int
		if dirX != 0 {
			tx = CoreTileX + dirX*depth
			ty = CoreTileY + spread
		} else {
			tx = CoreTileX + spread
			ty = CoreTileY + dirY*depth
		}
		if tx < 2 || tx >= GridWidth-2 || ty < 2 || ty >= GridHeight-2 {
			continue
		}
		if _, exists := r.occupied[[2]int{tx, ty}]; !exists {
			return tx, ty, true
		}
	}
	return 0, 0, false
}

func (r *Room) pickBotEncounterChoiceLocked(b *botBrain) string {
	pref := "array_overclock"
	switch b.persona {
	case botPersonaMiner:
		pref = "spirit_vein_surge"
	case botPersonaGuardian:
		pref = "aegis_blessing"
	}
	for _, opt := range r.encounter.Options {
		if opt.ID == pref {
			return opt.ID
		}
	}
	return r.encounter.Options[0].ID
}
