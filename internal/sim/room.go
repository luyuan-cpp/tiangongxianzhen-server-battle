package sim

import (
	"errors"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
)

const (
	GridWidth  = 32
	GridHeight = 24
	CoreTileX  = 16
	CoreTileY  = 12
)

type buildingEnt struct {
	protocol.BuildingState
	fireTimer  float64
	mineTimer  float64
	regenTimer float64
	shieldPool float64
	shieldMax  float64
}

type enemyEnt struct {
	protocol.EnemyState
	def         EnemyDef
	fireTimer   float64
	vulnTimer   float64 // Armor break / vulnerability from 紫霄雷阵
	burnTimer   float64 // Fire weekly affix DoT
	armorShield float64 // Metal weekly affix 10% armor shield
	aiState     int
	lane        int
	targetID    int
	thinkTimer  float64
	commitTimer float64
	strafeDir   float64
	interrupted bool
}

type projEnt struct {
	protocol.ProjectileState
	vx, vy float64
	damage int
	ttl    float64
}

type Room struct {
	mu                  sync.Mutex
	id                  string
	code                string
	mode                string
	mapID               string
	weeklyAffixID       int // Frozen 1..5 Wuxing affix (0 = none)
	seasonID            int
	endless             bool
	maxWaves            int
	sharedThemeID       string
	sharedMapSkinID     string
	platformCallbackURL string
	affixes             []string
	activeBuffs         []string

	startedAt        time.Time
	tick             int
	phase            string
	wave             int
	wavePrepTimer    float64
	enemiesSlain     int
	coreHP           int
	coreMaxHP        int
	nextEntityID     int
	rerollsLeft      int
	encounterIdx     int
	miningMult       float64
	fireRateMult     float64
	costDiscount     float64
	enemyHPMult      float64
	waveDelayMult    float64
	overclockTimer   float64 // 玄镜催阵 temporary overclock window
	tempCoreShield   float64 // 太清灵盾 temporary shield pool
	lastSkillEvent   string
	lastFireworkBy   string
	copper           int
	lead             int
	silicon          int

	players     map[string]*protocol.PlayerState
	buildings   map[int]*buildingEnt
	occupied    map[[2]int]int
	enemies     map[int]*enemyEnt
	projectiles map[int]*projEnt
	director    *enemyDirector
	advisor     TacticAdvisor
	botBrains   map[string]*botBrain
	encounter   protocol.EncounterState
	lastEmote   protocol.EmoteBroadcast
	settlement  protocol.SettlementSummary
	onSettle    func(cb protocol.SettlementCallback)
}

func NewRoom(req protocol.CreateRoomRequest, onSettle func(cb protocol.SettlementCallback)) (*Room, error) {
	if req.RoomID == "" {
		return nil, errors.New("room_id required")
	}
	for _, p := range req.Players {
		if p.CombatBonus != 0 {
			return nil, errors.New("fairplay violation: player combat_bonus must be 0")
		}
	}
	maxWaves := req.MaxWaves
	if maxWaves <= 0 {
		maxWaves = 5
	}
	endless := req.Mode == "endless"
	affixes := append([]string(nil), req.Affixes...)
	for _, a := range affixes {
		if a == "endless_mode" {
			endless = true
		}
	}

	if req.WeeklyAffixID < 0 || req.WeeklyAffixID > 5 {
		return nil, errors.New("invalid weekly_affix_id (must be 0..5)")
	}
	mapID := req.MapID
	if mapID == "" {
		mapID = "default_spirit_valley"
	}
	rerolls := 1
	if req.ExtraRerolls > 0 {
		rerolls = 2 // Strictly capped at +1 bonus reroll (0 stat advantage)
	}

	r := &Room{
		id:                  req.RoomID,
		code:                req.RoomCode,
		mode:                req.Mode,
		mapID:               mapID,
		weeklyAffixID:       req.WeeklyAffixID,
		seasonID:            req.SeasonID,
		endless:             endless,
		maxWaves:            maxWaves,
		sharedThemeID:       req.SharedThemeID,
		sharedMapSkinID:     req.SharedMapSkinID,
		platformCallbackURL: req.PlatformCallbackURL,
		affixes:             affixes,
		activeBuffs:         []string{},
		startedAt:           time.Now(),
		phase:               "prep",
		wave:                0,
		wavePrepTimer:       8.0,
		coreHP:              BlockCatalog["core-shard"].MaxHP,
		coreMaxHP:           BlockCatalog["core-shard"].MaxHP,
		nextEntityID:        1,
		rerollsLeft:         rerolls,
		miningMult:          1.0,
		fireRateMult:        1.0,
		costDiscount:        1.0,
		enemyHPMult:         1.0,
		waveDelayMult:       1.0,
		copper:              260,
		lead:                160,
		silicon:             40,
		players:             make(map[string]*protocol.PlayerState),
		buildings:           make(map[int]*buildingEnt),
		occupied:            make(map[[2]int]int),
		enemies:             make(map[int]*enemyEnt),
		projectiles:         make(map[int]*projEnt),
		director:            newEnemyDirector(req.RoomID),
		botBrains:           make(map[string]*botBrain),
		onSettle:            onSettle,
	}

	enableAITeammate := false
	for _, a := range affixes {
		switch a {
		case "rich_veins":
			r.miningMult *= 1.35
			r.copper += 80
		case "fast_waves":
			r.waveDelayMult *= 0.65
		case "iron_carapace":
			r.enemyHPMult *= 1.25
		case "ai_teammate":
			enableAITeammate = true
		}
	}

	// Place central Spirit Core and map-specific starter layout (all fair, 0-P2W)
	r.placeRawBuilding("core-shard", CoreTileX, CoreTileY, 0, "system")
	r.placeRawBuilding("mechanical-drill", CoreTileX-2, CoreTileY, 0, "system")
	r.placeRawBuilding("conveyor", CoreTileX-1, CoreTileY, 0, "system")
	r.placeRawBuilding("duo", CoreTileX+2, CoreTileY, 0, "system")
	if mapID == "jade_spring_realm" {
		r.placeRawBuilding("copper-wall", CoreTileX+3, CoreTileY+2, 0, "system")
		r.placeRawBuilding("copper-wall", CoreTileX-3, CoreTileY+2, 0, "system")
	} else if mapID == "artisan_foundry" {
		r.placeRawBuilding("conveyor", CoreTileX-1, CoreTileY+1, 0, "system")
		r.placeRawBuilding("power-node", CoreTileX, CoreTileY+2, 0, "system")
	}

	if r.weeklyAffixID == 4 { // Fire week: 15% tighter wave prep interval
		r.waveDelayMult *= 0.85
	}
	// Wuxing 5-point elastic spawn ring around central core (clean spacing for 1..5 players)
	spawnOffsets := [][2]float64{
		{-1.5, -1.6}, {1.5, -1.6}, {-2.2, 1.4}, {2.2, 1.4}, {0.0, -2.5},
	}
	for i, p := range req.Players {
		s1, s2, seal := p.Skill1ID, p.Skill2ID, p.SealID
		nick := p.Nickname
		botPersona := ""
		online := false
		if p.IsBot {
			brain := newBotBrain(req.RoomID, p.PlayerID, p.BotPersona)
			r.botBrains[p.PlayerID] = brain
			botPersona = brain.persona
			online = true
			ds1, ds2, dseal, dnick := defaultBotLoadout(brain.persona)
			if s1 == "" {
				s1 = ds1
			}
			if s2 == "" {
				s2 = ds2
			}
			if seal == "" {
				seal = dseal
			}
			if nick == "" {
				nick = dnick
			}
		}
		if s1 == "" {
			s1 = "skill_pozhen_leizhen"
		}
		if s2 == "" {
			s2 = "skill_taiping_lingdun"
		}
		if seal == "" {
			seal = "seal_pozhen_rui"
		}
		off := spawnOffsets[i%len(spawnOffsets)]
		r.players[p.PlayerID] = &protocol.PlayerState{
			PlayerID:    p.PlayerID,
			Nickname:    nick,
			SkinID:      p.SkinID,
			Online:      online,
			IsBot:       p.IsBot,
			BotPersona:  botPersona,
			X:           float64(CoreTileX) + off[0],
			Y:           float64(CoreTileY) + off[1],
			Skill1ID:    s1,
			Skill2ID:    s2,
			SealID:      seal,
			CombatBonus: 0,
		}
	}
	if enableAITeammate && len(r.players) < 5 && len(r.botBrains) == 0 {
		botID := "ai_companion_1"
		brain := newBotBrain(req.RoomID, botID, "")
		r.botBrains[botID] = brain
		s1, s2, seal, nick := defaultBotLoadout(brain.persona)
		off := spawnOffsets[len(r.players)%len(spawnOffsets)]
		r.players[botID] = &protocol.PlayerState{
			PlayerID:    botID,
			Nickname:    nick,
			SkinID:      "skin_caishen_qdao",
			Online:      true,
			IsBot:       true,
			BotPersona:  brain.persona,
			X:           float64(CoreTileX) + off[0],
			Y:           float64(CoreTileY) + off[1],
			Skill1ID:    s1,
			Skill2ID:    s2,
			SealID:      seal,
			CombatBonus: 0,
		}
	}
	return r, nil
}

func (r *Room) ID() string                  { return r.id }
func (r *Room) PlatformCallbackURL() string { return r.platformCallbackURL }

func (r *Room) placeRawBuilding(blockType string, tx, ty, rot int, owner string) *buildingEnt {
	def := BlockCatalog[blockType]
	id := r.nextEntityID
	r.nextEntityID++
	b := &buildingEnt{
		BuildingState: protocol.BuildingState{
			ID:        id,
			BlockType: blockType,
			SpriteKey: def.SpriteKey,
			TileX:     tx,
			TileY:     ty,
			Rotation:  rot % 4,
			HP:        def.MaxHP,
			MaxHP:     def.MaxHP,
			OwnerID:   owner,
		},
	}
	if def.IsShield {
		b.shieldMax = 260
		b.shieldPool = 260
	}
	r.buildings[id] = b
	r.occupied[[2]int{tx, ty}] = id
	return b
}

func (r *Room) PlayerConnect(ticket protocol.JoinTicket) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ticket.CombatBonus != 0 {
		return errors.New("fairplay violation: combat_bonus must be 0")
	}
	p, ok := r.players[ticket.PlayerID]
	if !ok {
		p = &protocol.PlayerState{
			PlayerID:    ticket.PlayerID,
			Nickname:    ticket.Nickname,
			SkinID:      ticket.SkinID,
			X:           float64(CoreTileX),
			Y:           float64(CoreTileY) - 2.0,
			CombatBonus: 0,
		}
		r.players[ticket.PlayerID] = p
	}
	p.Online = true
	if ticket.SkinID != "" {
		p.SkinID = ticket.SkinID
	}
	if ticket.RoomThemeID != "" && r.sharedThemeID == "" {
		r.sharedThemeID = ticket.RoomThemeID
	}
	return nil
}

func (r *Room) PlayerDisconnect(playerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.players[playerID]; ok {
		p.Online = false
	}
}

func (r *Room) HandleMessage(playerID string, msg protocol.ClientMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.players[playerID]
	if !ok {
		return errors.New("unknown player")
	}

	switch msg.Type {
	case "move_builder":
		p.X = clamp(msg.X, 0, float64(GridWidth-1))
		p.Y = clamp(msg.Y, 0, float64(GridHeight-1))
		return nil

	case "place_block":
		return r.placeBlockLocked(p, msg.BlockType, msg.TileX, msg.TileY, msg.Rotation)

	case "remove_block":
		id, exists := r.occupied[[2]int{msg.TileX, msg.TileY}]
		if !exists {
			return errors.New("tile empty")
		}
		b := r.buildings[id]
		if b.BlockType == "core-shard" {
			return errors.New("cannot remove spirit core")
		}
		def := BlockCatalog[b.BlockType]
		r.copper += def.CopperCost / 2
		r.lead += def.LeadCost / 2
		delete(r.occupied, [2]int{msg.TileX, msg.TileY})
		delete(r.buildings, id)
		return nil

	case "deploy_blueprint":
		bp, exists := BlueprintCatalog[msg.BlueprintID]
		if !exists {
			return errors.New("unknown blueprint")
		}
		placedAny := false
		for _, step := range bp {
			if err := r.placeBlockLocked(p, step.BlockType, msg.TileX+step.DX, msg.TileY+step.DY, step.Rotation); err == nil {
				placedAny = true
			}
		}
		if !placedAny {
			return errors.New("blueprint placement failed (occupied or insufficient ore)")
		}
		return nil

	case "start_wave":
		if r.phase == "prep" {
			r.spawnNextWaveLocked()
		}
		return nil

	case "choose_encounter":
		if !r.encounter.Active {
			return errors.New("no active encounter")
		}
		return r.applyEncounterLocked(msg.ChoiceID)

	case "reroll_encounter":
		if !r.encounter.Active || r.rerollsLeft <= 0 {
			return errors.New("no encounter rerolls left")
		}
		r.rerollsLeft--
		r.encounterIdx = (r.encounterIdx + 1) % len(EncounterPool)
		r.refreshEncounterOptionsLocked()
		return nil

	case "skip_encounter":
		if !r.encounter.Active {
			return errors.New("no active encounter")
		}
		r.copper += r.encounter.SkipCopperBonus
		r.lead += r.encounter.SkipLeadBonus
		r.encounter.Active = false
		r.phase = "prep"
		r.wavePrepTimer = 4.0 * r.waveDelayMult
		return nil

	case "cast_skill":
		return r.castCommanderSkillLocked(p, msg.SkillID, msg.X, msg.Y)

	case "cast_firework":
		r.lastFireworkBy = p.Nickname
		return nil

	case "send_emote":
		r.lastEmote = protocol.EmoteBroadcast{
			PlayerID: p.PlayerID,
			Nickname: p.Nickname,
			EmoteID:  msg.EmoteID,
			Tick:     r.tick,
		}
		return nil

	case "finish_extract":
		if r.phase != "victory" && r.phase != "defeat" {
			r.finishLocked(r.wave >= 1)
		}
		return nil

	case "ping":
		return nil
	default:
		return errors.New("unsupported message type: " + msg.Type)
	}
}

func (r *Room) placeBlockLocked(p *protocol.PlayerState, blockType string, tx, ty, rot int) error {
	if r.phase == "victory" || r.phase == "defeat" {
		return errors.New("match ended")
	}
	def, ok := BlockCatalog[blockType]
	if !ok || blockType == "core-shard" {
		return errors.New("invalid block type")
	}
	if tx < 0 || tx >= GridWidth || ty < 0 || ty >= GridHeight {
		return errors.New("tile out of bounds")
	}
	if _, exists := r.occupied[[2]int{tx, ty}]; exists {
		return errors.New("tile occupied")
	}
	copperCost := int(math.Round(float64(def.CopperCost) * r.costDiscount))
	leadCost := int(math.Round(float64(def.LeadCost) * r.costDiscount))
	if r.copper < copperCost || r.lead < leadCost {
		return errors.New("insufficient resources")
	}
	r.copper -= copperCost
	r.lead -= leadCost
	r.placeRawBuilding(blockType, tx, ty, rot, p.PlayerID)
	p.BuiltCount++
	return nil
}

func (r *Room) refreshEncounterOptionsLocked() {
	opts := make([]protocol.EncounterOption, 0, 3)
	for i := 0; i < 3 && i < len(EncounterPool); i++ {
		opts = append(opts, EncounterPool[(r.encounterIdx+i)%len(EncounterPool)])
	}
	r.encounter = protocol.EncounterState{
		Active:          true,
		RerollsLeft:     r.rerollsLeft,
		SkipCopperBonus: 60,
		SkipLeadBonus:   40,
		Options:         opts,
	}
}

func (r *Room) applyEncounterLocked(choiceID string) error {
	switch choiceID {
	case "spirit_vein_surge":
		r.miningMult *= 1.35
		r.copper += 60
		r.lead += 40
	case "array_overclock":
		r.fireRateMult *= 1.25
	case "aegis_blessing":
		r.coreHP = minInt(r.coreMaxHP, r.coreHP+300)
		for _, b := range r.buildings {
			b.HP = minInt(b.MaxHP, b.HP+120)
		}
	case "artisan_discount":
		r.costDiscount *= 0.80
	default:
		return errors.New("unknown encounter choice")
	}
	r.activeBuffs = append(r.activeBuffs, choiceID)
	r.encounter.Active = false
	r.phase = "prep"
	r.wavePrepTimer = 4.0 * r.waveDelayMult
	return nil
}

func (r *Room) castCommanderSkillLocked(p *protocol.PlayerState, skillID string, tx, ty float64) error {
	if r.phase == "victory" || r.phase == "defeat" {
		return errors.New("match ended")
	}
	var cdPtr *float64
	switch skillID {
	case p.Skill1ID:
		cdPtr = &p.Skill1CD
	case p.Skill2ID:
		cdPtr = &p.Skill2CD
	default:
		return errors.New("skill not equipped in player loadout")
	}
	if *cdPtr > 0 {
		return errors.New("skill on cooldown")
	}
	if tx == 0 && ty == 0 {
		tx, ty = float64(CoreTileX), float64(CoreTileY)
	}
	cdScale := 1.0
	if r.weeklyAffixID == 3 { // Water week: -15% commander skill CD
		cdScale *= 0.85
	}
	resonated := false

	switch skillID {
	case "skill_pozhen_leizhen":
		baseCD := 18.0 * cdScale
		for eid, e := range r.enemies {
			if dist(e.X, e.Y, tx, ty) <= 6.5 {
				e.HP -= 55
				e.vulnTimer = 6.0
				e.interrupted = true
				if p.SealID == "seal_pozhen_rui" && e.armorShield > 0 {
					e.armorShield = 0
				}
				if r.director != nil {
					r.director.recordEnemyDamage(e.X, e.Y, 55, e.HP <= 0)
				}
				if e.HP <= 0 {
					delete(r.enemies, eid)
					r.enemiesSlain++
					r.copper += 8
					r.lead += 5
					for _, pl := range r.players {
						if pl.Online {
							pl.KillsAssist++
						}
					}
				}
			}
		}
		if p.SealID == "seal_pozhen_rui" {
			resonated = true
			baseCD *= 0.70 // 30% cooldown refund resonance
		}
		*cdPtr = baseCD

	case "skill_taiping_lingdun":
		baseCD := 22.0 * cdScale
		shieldAmt := 220.0
		if p.SealID == "seal_guzhen_shou" {
			resonated = true
			shieldAmt *= 1.15 // +15% shield resonance
		}
		r.tempCoreShield += shieldAmt
		*cdPtr = baseCD

	case "skill_qinglian_runsheng":
		baseCD := 20.0 * cdScale
		for _, b := range r.buildings {
			if dist(float64(b.TileX), float64(b.TileY), tx, ty) <= 6.5 {
				heal := 140
				if p.SealID == "seal_kudong_ji" && b.HP*100 <= b.MaxHP*40 {
					heal = int(float64(heal) * 1.20)
				}
				b.HP = minInt(b.MaxHP, b.HP+heal)
				if b.BlockType == "core-shard" {
					r.coreHP = b.HP
				}
			}
		}
		if r.weeklyAffixID == 2 { // Wood week: healing grants +10 copper
			r.copper += 10
		}
		if p.SealID == "seal_kudong_ji" {
			resonated = true
			baseCD *= 0.75 // -25% CD resonance
		}
		*cdPtr = baseCD

	case "skill_xuanjing_yufa":
		baseCD := 24.0 * cdScale
		r.overclockTimer = 8.0
		if p.SealID == "seal_juxi_yuan" {
			resonated = true
			r.copper += 15
		}
		*cdPtr = baseCD

	case "skill_lihuo_fenzhen":
		baseCD := 19.0 * cdScale
		burst := 45
		burnDur := 5.0
		if p.SealID == "seal_lihuo_zhuo" {
			resonated = true
			burst += 35
			burnDur = 10.0
		}
		for eid, e := range r.enemies {
			if dist(e.X, e.Y, tx, ty) <= 6.5 {
				e.HP -= burst
				e.interrupted = true
				if burnDur > e.burnTimer {
					e.burnTimer = burnDur
				}
				if r.director != nil {
					r.director.recordEnemyDamage(e.X, e.Y, float64(burst), e.HP <= 0)
				}
				if e.HP <= 0 {
					delete(r.enemies, eid)
					r.enemiesSlain++
					r.copper += 8
					r.lead += 5
					for _, pl := range r.players {
						if pl.Online {
							pl.KillsAssist++
						}
					}
				}
			}
		}
		*cdPtr = baseCD
	default:
		return errors.New("unknown commander skill: " + skillID)
	}

	if resonated {
		p.ResonanceTriggers++
		r.lastSkillEvent = p.Nickname + ":" + skillID + ":RESONANCE"
	} else {
		r.lastSkillEvent = p.Nickname + ":" + skillID
	}
	return nil
}

func (r *Room) spawnNextWaveLocked() {
	r.wave++
	r.phase = "wave"
	// Xuanming pve-team-size-matching principle: scale enemy wave gently with squad size (1..5 Wuxing elastic)
	playerScale := len(r.players)
	if playerScale < 1 {
		playerScale = 1
	}
	if playerScale > 5 {
		playerScale = 5
	}
	count := 2 + r.wave + playerScale
	r.director.planWave(r.wave, count)
	// Spawn Echelon 0 immediately so scouts telegraph the wave lane on tick 0.
	r.tickPendingSpawnsLocked(0)
}

func (r *Room) Tick(dt float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.phase == "victory" || r.phase == "defeat" {
		return
	}
	r.tick++
	if r.overclockTimer > 0 {
		r.overclockTimer = math.Max(0, r.overclockTimer-dt)
	}
	for _, p := range r.players {
		if p.Skill1CD > 0 {
			p.Skill1CD = math.Max(0, p.Skill1CD-dt)
		}
		if p.Skill2CD > 0 {
			p.Skill2CD = math.Max(0, p.Skill2CD-dt)
		}
	}

	// 1. Power linkage check
	powerNodes := make([]*buildingEnt, 0)
	for _, b := range r.buildings {
		if BlockCatalog[b.BlockType].IsPowerNode {
			powerNodes = append(powerNodes, b)
		}
	}
	for _, b := range r.buildings {
		b.Powered = false
		for _, pn := range powerNodes {
			if dist(float64(b.TileX), float64(b.TileY), float64(pn.TileX), float64(pn.TileY)) <= BlockCatalog["power-node"].Range {
				b.Powered = true
				break
			}
		}
	}

	// 2. Logistics & support buildings (drills, kilns, regen-projector pulse, force-projector shield)
	conveyorBonus := 1.0
	for _, b := range r.buildings {
		if BlockCatalog[b.BlockType].IsConveyor {
			conveyorBonus += 0.04
		}
	}
	if conveyorBonus > 1.8 {
		conveyorBonus = 1.8
	}

	for _, b := range r.buildings {
		def := BlockCatalog[b.BlockType]
		if def.IsDrill {
			b.mineTimer += dt * r.miningMult * conveyorBonus
			if b.mineTimer >= 1.5 {
				b.mineTimer -= 1.5
				r.copper += 6
				r.lead += 4
			}
		}
		if def.IsKiln && r.copper >= 2 && r.lead >= 2 {
			b.mineTimer += dt
			if b.mineTimer >= 2.5 {
				b.mineTimer -= 2.5
				r.copper -= 2
				r.lead -= 2
				r.silicon += 3
			}
		}
		if def.IsRegen {
			b.regenTimer += dt
			if b.PulseAlpha > 0 {
				b.PulseAlpha = math.Max(0, b.PulseAlpha-dt*1.6)
			}
			if b.regenTimer >= 2.5 {
				b.regenTimer -= 2.5
				b.PulseAlpha = 1.0 // Triggers regen-projector-glow.png pulse in client
				heal := 25
				if b.Powered {
					heal = 40
				}
				for _, target := range r.buildings {
					if dist(float64(b.TileX), float64(b.TileY), float64(target.TileX), float64(target.TileY)) <= def.Range {
						target.HP = minInt(target.MaxHP, target.HP+heal)
					}
				}
			}
		}
		if def.IsShield {
			regen := 12.0
			if b.Powered {
				regen = 22.0
			}
			b.shieldPool = math.Min(b.shieldMax, b.shieldPool+regen*dt)
			b.ShieldLoad = clamp(1.0-(b.shieldPool/b.shieldMax), 0, 1)
		}
	}

	// 3. Prep countdown -> auto wave start, staggered echelon spawns, and opt-in bot teammates
	if r.phase == "prep" {
		r.wavePrepTimer -= dt
		if r.wavePrepTimer <= 0 {
			r.spawnNextWaveLocked()
		}
	}
	if r.phase == "wave" {
		r.tickPendingSpawnsLocked(dt)
	}
	r.stepBotTeammatesLocked(dt)

	// 4. Turrets fire at nearest enemy
	for _, b := range r.buildings {
		def := BlockCatalog[b.BlockType]
		if def.Damage <= 0 || def.FireCooldown <= 0 {
			continue
		}
		if b.fireTimer > 0 {
			b.fireTimer -= dt * r.fireRateMult
		}
		if b.fireTimer > 0 || len(r.enemies) == 0 {
			continue
		}
		var nearest *enemyEnt
		bestD := def.Range + 0.001
		for _, e := range r.enemies {
			d := dist(float64(b.TileX), float64(b.TileY), e.X, e.Y)
			if d < bestD {
				bestD = d
				nearest = e
			}
		}
		if nearest != nil {
			cd := def.FireCooldown
			if b.Powered {
				cd *= 0.80
			}
			b.fireTimer = cd
			r.spawnProjectileLocked(def.ProjectileType, float64(b.TileX), float64(b.TileY), nearest.X, nearest.Y, def.Damage, false)
		}
	}

	// 5. Enemies execute human-like mini-FSM, target scoring, and heat-guided flanking
	enemyIDs := make([]int, 0, len(r.enemies))
	for eid := range r.enemies {
		enemyIDs = append(enemyIDs, eid)
	}
	sort.Ints(enemyIDs)
	for _, eid := range enemyIDs {
		if e, ok := r.enemies[eid]; ok {
			r.stepEnemyAILocked(e, dt)
		}
	}

	// 6. Advance projectiles & resolve hits
	for pid, pr := range r.projectiles {
		pr.X += pr.vx * dt
		pr.Y += pr.vy * dt
		pr.ttl -= dt
		hit := false
		if !pr.FromEnemy {
			for eid, e := range r.enemies {
				if dist(pr.X, pr.Y, e.X, e.Y) <= 0.75 {
					dmg := float64(pr.damage)
					if e.vulnTimer > 0 {
						dmg *= 1.18
					}
					if r.weeklyAffixID == 1 && (e.vulnTimer > 0 || e.HP*100 <= e.MaxHP*50) { // Metal week +18% vs vulnerable/low HP
						dmg *= 1.18
					}
					if r.weeklyAffixID == 4 { // Fire week burn DoT
						e.burnTimer = 2.0
					}
					if e.armorShield > 0 {
						abs := math.Min(e.armorShield, dmg)
						e.armorShield -= abs
						dmg -= abs
					}
					e.HP -= int(math.Round(dmg))
					hit = true
					if r.director != nil {
						r.director.recordEnemyDamage(e.X, e.Y, dmg, e.HP <= 0)
					}
					if e.HP <= 0 {
						delete(r.enemies, eid)
						r.enemiesSlain++
						r.copper += 8
						r.lead += 5
						for _, p := range r.players {
							if p.Online {
								p.KillsAssist++
							}
						}
					}
					break
				}
			}
		} else {
			for bid, b := range r.buildings {
				if dist(pr.X, pr.Y, float64(b.TileX), float64(b.TileY)) <= 0.75 {
					dmg := pr.damage
					if r.weeklyAffixID == 5 { // Earth week enemy +12% dmg, countered by shield reflect
						dmg = int(math.Round(float64(dmg) * 1.12))
					}
					r.applyDamageToBuildingLocked(bid, b, dmg)
					hit = true
					break
				}
			}
		}
		if hit || pr.ttl <= 0 || pr.X < -1 || pr.X > GridWidth+1 || pr.Y < -1 || pr.Y > GridHeight+1 {
			delete(r.projectiles, pid)
		}
	}
	// Tick enemy vulnerability & burn status
	for eid, e := range r.enemies {
		if e.vulnTimer > 0 {
			e.vulnTimer = math.Max(0, e.vulnTimer-dt)
		}
		if e.burnTimer > 0 {
			e.burnTimer = math.Max(0, e.burnTimer-dt)
			if r.tick%10 == 0 {
				e.HP -= 6
				if e.HP <= 0 {
					delete(r.enemies, eid)
					r.enemiesSlain++
				}
			}
		}
	}

	// 7. Wave clear / Victory / Encounter transition
	pendingLeft := 0
	if r.director != nil {
		pendingLeft = len(r.director.pendingSpawns)
	}
	if r.phase == "wave" && len(r.enemies) == 0 && pendingLeft == 0 {
		if !r.endless && r.wave >= r.maxWaves {
			r.finishLocked(true)
		} else {
			r.phase = "encounter"
			r.encounterIdx = (r.wave - 1) % len(EncounterPool)
			r.refreshEncounterOptionsLocked()
			r.requestAsyncWaveAdviceLocked()
		}
	}
}

func (r *Room) applyDamageToBuildingLocked(bid int, b *buildingEnt, dmg int) {
	// Check 太清灵盾 temporary shield pool first
	if r.tempCoreShield > 0 && dmg > 0 {
		abs := math.Min(r.tempCoreShield, float64(dmg))
		r.tempCoreShield -= abs
		dmg -= int(abs)
		if dmg <= 0 {
			return
		}
	}
	// Check force-projector shield absorption first
	for _, sb := range r.buildings {
		if BlockCatalog[sb.BlockType].IsShield && sb.shieldPool > 0 {
			if dist(float64(sb.TileX), float64(sb.TileY), float64(b.TileX), float64(b.TileY)) <= BlockCatalog["force-projector"].Range {
				absorbed := math.Min(sb.shieldPool, float64(dmg))
				sb.shieldPool -= absorbed
				sb.ShieldLoad = clamp(1.0-(sb.shieldPool/sb.shieldMax), 0, 1)
				dmg -= int(absorbed)
				if dmg <= 0 {
					return
				}
			}
		}
	}
	b.HP -= dmg
	if r.director != nil {
		r.director.recordBuildingDamage(float64(b.TileX), float64(b.TileY), dmg, b.HP <= 0)
	}
	if b.BlockType == "core-shard" {
		r.coreHP = maxInt(0, b.HP)
		if r.coreHP <= 0 {
			r.finishLocked(false)
		}
		return
	}
	if b.HP <= 0 {
		delete(r.occupied, [2]int{b.TileX, b.TileY})
		delete(r.buildings, bid)
	}
}

func (r *Room) spawnProjectileLocked(ptype string, sx, sy, tx, ty float64, dmg int, fromEnemy bool) {
	vis, ok := ProjectileCatalog[ptype]
	if !ok {
		vis = ProjectileCatalog["bullet"]
		ptype = "bullet"
	}
	dx, dy := tx-sx, ty-sy
	d := math.Hypot(dx, dy)
	if d < 0.001 {
		d = 1
	}
	id := r.nextEntityID
	r.nextEntityID++
	r.projectiles[id] = &projEnt{
		ProjectileState: protocol.ProjectileState{
			ID:             id,
			ProjectileType: ptype,
			FrontSpriteKey: vis.FrontSpriteKey,
			BackSpriteKey:  vis.BackSpriteKey,
			X:              sx,
			Y:              sy,
			AngleDeg:       math.Atan2(dy, dx) * 180 / math.Pi,
			FromEnemy:      fromEnemy,
		},
		vx:     (dx / d) * vis.Speed,
		vy:     (dy / d) * vis.Speed,
		damage: dmg,
		ttl:    2.2,
	}
}

func (r *Room) finishLocked(victory bool) {
	if r.settlement.Settled {
		return
	}
	if victory {
		r.phase = "victory"
	} else {
		r.phase = "defeat"
	}
	dur := int(time.Since(r.startedAt).Seconds())
	if dur < 1 {
		dur = 1
	}
	plist := make([]protocol.PlayerSettlement, 0, len(r.players))
	for _, p := range r.players {
		xp := 40 + r.wave*25 + p.BuiltCount*4 + p.KillsAssist*2
		jade := 20 + r.wave*12
		if victory {
			xp += 80
			jade += 40
		}
		plist = append(plist, protocol.PlayerSettlement{
			PlayerID:     p.PlayerID,
			Nickname:     p.Nickname,
			BuiltCount:   p.BuiltCount,
			KillsAssist:  p.KillsAssist,
			PassXPEarned: xp,
			SpiritJade:   jade,
		})
	}
	sort.Slice(plist, func(i, j int) bool { return plist[i].PlayerID < plist[j].PlayerID })

	r.settlement = protocol.SettlementSummary{
		Settled:         true,
		Victory:         victory,
		WavesCleared:    r.wave,
		EnemiesSlain:    r.enemiesSlain,
		DurationSec:     dur,
		MapID:           r.mapID,
		SharedThemeID:   r.sharedThemeID,
		SharedMapSkinID: r.sharedMapSkinID,
		Players:         plist,
	}

	if r.onSettle != nil {
		cb := protocol.SettlementCallback{
			RoomID:          r.id,
			RoomCode:        r.code,
			MapID:           r.mapID,
			Victory:         victory,
			WavesCleared:    r.wave,
			Endless:         r.endless,
			EnemiesSlain:    r.enemiesSlain,
			DurationSec:     dur,
			SharedThemeID:   r.sharedThemeID,
			SharedMapSkinID: r.sharedMapSkinID,
			CombatBonus:     0,
			Players:         plist,
		}
		go r.onSettle(cb)
	}
}

func (r *Room) Snapshot() protocol.ServerSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	players := make([]protocol.PlayerState, 0, len(r.players))
	for _, p := range r.players {
		players = append(players, *p)
	}
	sort.Slice(players, func(i, j int) bool { return players[i].PlayerID < players[j].PlayerID })

	buildings := make([]protocol.BuildingState, 0, len(r.buildings))
	for _, b := range r.buildings {
		buildings = append(buildings, b.BuildingState)
	}
	sort.Slice(buildings, func(i, j int) bool { return buildings[i].ID < buildings[j].ID })

	enemies := make([]protocol.EnemyState, 0, len(r.enemies))
	for _, e := range r.enemies {
		enemies = append(enemies, e.EnemyState)
	}
	sort.Slice(enemies, func(i, j int) bool { return enemies[i].ID < enemies[j].ID })

	projs := make([]protocol.ProjectileState, 0, len(r.projectiles))
	for _, pr := range r.projectiles {
		projs = append(projs, pr.ProjectileState)
	}
	sort.Slice(projs, func(i, j int) bool { return projs[i].ID < projs[j].ID })

	aiPersona, aiTactic, aiIntent := "", "", ""
	if r.director != nil {
		aiPersona = r.director.persona
		aiTactic = r.director.activeTactic
		aiIntent = r.director.intentHint
	}

	return protocol.ServerSnapshot{
		Type:            "snapshot",
		RoomID:          r.id,
		RoomCode:        r.code,
		MapID:           r.mapID,
		WeeklyAffixID:   r.weeklyAffixID,
		SeasonID:        r.seasonID,
		Tick:            r.tick,
		Phase:           r.phase,
		Wave:            r.wave,
		MaxWaves:        r.maxWaves,
		Endless:         r.endless,
		GridWidth:       GridWidth,
		GridHeight:      GridHeight,
		CoreHP:          r.coreHP,
		CoreMaxHP:       r.coreMaxHP,
		SharedThemeID:   r.sharedThemeID,
		SharedMapSkinID: r.sharedMapSkinID,
		LastSkillEvent:  r.lastSkillEvent,
		LastFireworkBy:  r.lastFireworkBy,
		AiPersona:       aiPersona,
		AiTactic:        aiTactic,
		AiIntentHint:    aiIntent,
		CombatBonus:     0,
		ServerMs:      time.Now().UnixMilli(),
		Affixes:       append([]string(nil), r.affixes...),
		ActiveBuffs:   append([]string(nil), r.activeBuffs...),
		Resources: []protocol.ResourceEntry{
			{ItemID: "copper", Amount: r.copper},
			{ItemID: "lead", Amount: r.lead},
			{ItemID: "silicon", Amount: r.silicon},
		},
		Players:     players,
		Buildings:   buildings,
		Enemies:     enemies,
		Projectiles: projs,
		Encounter:   r.encounter,
		LastEmote:   r.lastEmote,
		Settlement:  r.settlement,
	}
}

func dist(ax, ay, bx, by float64) float64 { return math.Hypot(ax-bx, ay-by) }
func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
