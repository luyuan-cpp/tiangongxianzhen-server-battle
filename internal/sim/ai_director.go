package sim

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
)

const (
	personaRaider  = "raider"  // Probes one flank then cuts exposed drills / power nodes
	personaSiege   = "siege"   // Heavy vanguard ahead, ranged merui behind targeting regen/turrets
	personaBreaker = "breaker" // Concentrates on observed breach lanes straight toward core

	tacticProbeFlank        = "probe_flank"
	tacticConcentrateBreach = "concentrate_breach"
	tacticSiegePush         = "siege_push"
	tacticPincerSplit       = "pincer_split"

	laneWest  = 0
	laneEast  = 1
	laneNorth = 2
	laneSouth = 3

	aiStateScout    = 0
	aiStateAdvance  = 1
	aiStateSkirmish = 2
	aiStateCommit   = 3

	advisorTimeout = 1500 * time.Millisecond
)

var laneNamesZH = [4]string{"左路", "右路", "上路", "下路"}

var personaNamesZH = map[string]string{
	personaRaider:  "奇袭偷矿流",
	personaSiege:   "阵地平推流",
	personaBreaker: "死磕破点流",
}

// WaveSummary is a compact, fog-of-war-safe snapshot passed to an optional async TacticAdvisor
// during the paused wave-gap encounter window.
type WaveSummary struct {
	RoomID      string     `json:"room_id"`
	NextWave    int        `json:"next_wave"`
	Persona     string     `json:"persona"`
	LaneDanger  [4]float64 `json:"lane_danger"`
	LaneBreach  [4]float64 `json:"lane_breach"`
	CoreHPRatio float64    `json:"core_hp_ratio"`
	TurretCount int        `json:"turret_count"`
	DrillCount  int        `json:"drill_count"`
}

// TacticAdvice uses fixed enums only so external/LLM advisors can never inject invalid actions or unsafe free text.
type TacticAdvice struct {
	Wave     int    `json:"wave"`      // Stale-state guard: must equal upcoming wave number
	TacticID string `json:"tactic_id"` // One of tacticProbeFlank | tacticConcentrateBreach | tacticSiegePush | tacticPincerSplit
	Lane     int    `json:"lane"`      // 0..3, or -1 to let local utility pick
	HintKey  string `json:"hint_key"`  // Optional fixed script key from advisorHintScripts
}

// TacticAdvisor is an optional async wave-gap advisor (e.g. wave-break LLM director).
// Calls run off the 20Hz loop with a strict 1.5s timeout and stale-wave rejection.
type TacticAdvisor interface {
	Advise(ctx context.Context, summary WaveSummary) (TacticAdvice, error)
}

var advisorHintScripts = map[string]string{
	"adapt_flank":  "侦察反馈主路火力过密，下波改道侧翼切入后排灵矿",
	"press_breach": "已探明防线薄弱缺口，集中兵力从原突破口强攻",
	"siege_shield": "前方护盾与愈阵完整，重装压阵掩护远程点杀后排",
	"pincer_split": "正面僵持不下，分兵双翼牵制消耗掌阵冷却",
}

type pendingSpawn struct {
	delay    float64
	unitType string
	lane     int
	role     int // aiStateScout | aiStateAdvance
	offset   float64
}

type enemyDirector struct {
	rng           *rand.Rand
	persona       string
	activeTactic  string
	primaryLane   int
	flankLane     int
	intentHint    string
	dangerHeat    [GridWidth * GridHeight]float64
	breachHeat    [GridWidth * GridHeight]float64
	pendingSpawns []pendingSpawn
	pendingAdvice *TacticAdvice
}

func newEnemyDirector(roomID string) *enemyDirector {
	seed := fnv64(roomID)
	rng := rand.New(rand.NewSource(seed))
	personas := []string{personaRaider, personaSiege, personaBreaker}
	p := personas[rng.Intn(len(personas))]
	return &enemyDirector{
		rng:          rng,
		persona:      p,
		activeTactic: tacticProbeFlank,
		primaryLane:  rng.Intn(4),
		flankLane:    laneEast,
		intentHint:   "【" + personaNamesZH[p] + "】妖潮正在集结探路",
	}
}

func fnv64(s string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return int64(h.Sum64())
}

func isValidTacticID(id string) bool {
	switch id {
	case tacticProbeFlank, tacticConcentrateBreach, tacticSiegePush, tacticPincerSplit:
		return true
	default:
		return false
	}
}

func waveAggression(wave int) float64 {
	// Ramp tactical ruthlessness gently so wave 1 never feels punishing to casual players.
	switch {
	case wave <= 1:
		return 0.35
	case wave == 2:
		return 0.70
	default:
		return 1.0
	}
}

func laneOf(x, y float64) int {
	dx := x - float64(CoreTileX)
	dy := y - float64(CoreTileY)
	if math.Abs(dx) >= math.Abs(dy) {
		if dx < 0 {
			return laneWest
		}
		return laneEast
	}
	if dy >= 0 {
		return laneNorth
	}
	return laneSouth
}

func oppositeLane(lane int) int {
	switch lane {
	case laneWest:
		return laneEast
	case laneEast:
		return laneWest
	case laneNorth:
		return laneSouth
	default:
		return laneNorth
	}
}

func (d *enemyDirector) stampGrid(grid *[GridWidth * GridHeight]float64, x, y, amount float64) {
	cx := int(math.Round(x))
	cy := int(math.Round(y))
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			nx, ny := cx+dx, cy+dy
			if nx < 0 || nx >= GridWidth || ny < 0 || ny >= GridHeight {
				continue
			}
			w := 1.0
			if dx != 0 || dy != 0 {
				w = 0.45
			}
			idx := ny*GridWidth + nx
			grid[idx] = math.Min(400.0, grid[idx]+amount*w)
		}
	}
}

func (d *enemyDirector) recordEnemyDamage(x, y float64, dmg float64, killed bool) {
	amt := dmg * 0.25
	if killed {
		amt += 35.0
	}
	d.stampGrid(&d.dangerHeat, x, y, amt)
}

func (d *enemyDirector) recordBuildingDamage(x, y float64, dmg int, destroyed bool) {
	amt := float64(dmg) * 0.25
	if destroyed {
		amt += 45.0
	}
	d.stampGrid(&d.breachHeat, x, y, amt)
}

func (d *enemyDirector) decayMemory() {
	for i := range d.dangerHeat {
		d.dangerHeat[i] *= 0.78
		d.breachHeat[i] *= 0.78
	}
}

func (d *enemyDirector) heatAt(grid *[GridWidth * GridHeight]float64, x, y float64) float64 {
	tx := int(math.Round(clamp(x, 0, GridWidth-1)))
	ty := int(math.Round(clamp(y, 0, GridHeight-1)))
	return grid[ty*GridWidth+tx]
}

func (d *enemyDirector) laneStats() (danger [4]float64, breach [4]float64) {
	for ty := 0; ty < GridHeight; ty++ {
		for tx := 0; tx < GridWidth; tx++ {
			idx := ty*GridWidth + tx
			if d.dangerHeat[idx] == 0 && d.breachHeat[idx] == 0 {
				continue
			}
			l := laneOf(float64(tx), float64(ty))
			danger[l] += d.dangerHeat[idx]
			breach[l] += d.breachHeat[idx]
		}
	}
	return danger, breach
}

// softmaxPick chooses an index using temperature-scaled weights for human-like bounded variety.
func (d *enemyDirector) softmaxPick(scores []float64, temp float64) int {
	if len(scores) == 0 {
		return 0
	}
	if temp <= 0.01 {
		temp = 0.01
	}
	maxS := scores[0]
	for _, s := range scores[1:] {
		if s > maxS {
			maxS = s
		}
	}
	weights := make([]float64, len(scores))
	sum := 0.0
	for i, s := range scores {
		w := math.Exp((s - maxS) / temp)
		weights[i] = w
		sum += w
	}
	if sum <= 0 || math.IsNaN(sum) {
		return 0
	}
	pick := d.rng.Float64() * sum
	acc := 0.0
	for i, w := range weights {
		acc += w
		if pick <= acc {
			return i
		}
	}
	return len(scores) - 1
}

func (d *enemyDirector) chooseLane(danger, breach [4]float64, avoidLane int, preferBreach bool) int {
	scores := make([]float64, 4)
	maxD := 1.0
	maxB := 1.0
	for l := 0; l < 4; l++ {
		if danger[l] > maxD {
			maxD = danger[l]
		}
		if breach[l] > maxB {
			maxB = breach[l]
		}
	}
	for l := 0; l < 4; l++ {
		normD := danger[l] / maxD
		normB := breach[l] / maxB
		score := 1.0 - 1.35*normD + 0.65*normB
		if preferBreach {
			score = 1.0 + 1.55*normB - 0.75*normD
		}
		if l == avoidLane {
			score -= 1.8
		}
		scores[l] = score
	}
	return d.softmaxPick(scores, 0.35)
}

func (d *enemyDirector) planWave(wave, count int) {
	if wave > 1 {
		d.decayMemory()
	}
	danger, breach := d.laneStats()

	// Check if an async wave-gap advisor supplied a valid, non-stale plan.
	advisedLane := -1
	advisedHint := ""
	tactic := ""
	if d.pendingAdvice != nil && d.pendingAdvice.Wave == wave && isValidTacticID(d.pendingAdvice.TacticID) {
		tactic = d.pendingAdvice.TacticID
		if d.pendingAdvice.Lane >= 0 && d.pendingAdvice.Lane < 4 {
			advisedLane = d.pendingAdvice.Lane
		}
		if script, ok := advisorHintScripts[d.pendingAdvice.HintKey]; ok {
			advisedHint = script
		}
	}
	d.pendingAdvice = nil

	if tactic == "" {
		tactics := []string{tacticProbeFlank, tacticConcentrateBreach, tacticSiegePush, tacticPincerSplit}
		scores := make([]float64, len(tactics))

		minD, maxD, maxB := danger[0], danger[0], breach[0]
		for l := 1; l < 4; l++ {
			if danger[l] < minD {
				minD = danger[l]
			}
			if danger[l] > maxD {
				maxD = danger[l]
			}
			if breach[l] > maxB {
				maxB = breach[l]
			}
		}
		dangerSpread := (maxD - minD) > 40.0

		for i, t := range tactics {
			s := 1.0
			switch d.persona {
			case personaRaider:
				if t == tacticProbeFlank {
					s += 0.9
				} else if t == tacticPincerSplit {
					s += 0.55
				}
			case personaSiege:
				if t == tacticSiegePush {
					s += 0.95
				} else if t == tacticConcentrateBreach {
					s += 0.4
				}
			case personaBreaker:
				if t == tacticConcentrateBreach {
					s += 0.95
				} else if t == tacticSiegePush {
					s += 0.45
				}
			}
			if dangerSpread && (t == tacticProbeFlank || t == tacticPincerSplit) {
				s += 0.65
			}
			if maxB > 35.0 && t == tacticConcentrateBreach {
				s += 0.75
			}
			if wave%5 == 0 && t == tacticSiegePush {
				s += 0.85
			}
			if wave == 1 && t == tacticPincerSplit {
				s -= 0.5 // Keep opening wave readable for casual players
			}
			scores[i] = s
		}
		tactic = tactics[d.softmaxPick(scores, 0.35)]
	}
	d.activeTactic = tactic

	preferBreach := tactic == tacticConcentrateBreach || d.persona == personaBreaker
	if advisedLane >= 0 {
		d.primaryLane = advisedLane
	} else {
		d.primaryLane = d.chooseLane(danger, breach, -1, preferBreach)
	}
	d.flankLane = d.chooseLane(danger, breach, d.primaryLane, false)
	if d.flankLane == d.primaryLane {
		d.flankLane = oppositeLane(d.primaryLane)
	}

	// Build readable commander callout so players can perceive the human-like intent.
	tag := "【" + personaNamesZH[d.persona] + "】"
	if advisedHint != "" {
		d.intentHint = tag + advisedHint
	} else {
		hotLane := -1
		hotVal := 45.0
		for l := 0; l < 4; l++ {
			if danger[l] > hotVal {
				hotVal = danger[l]
				hotLane = l
			}
		}
		switch tactic {
		case tacticProbeFlank:
			if hotLane >= 0 && hotLane != d.flankLane {
				d.intentHint = tag + laneNamesZH[hotLane] + "火力过密，先遣试探" + laneNamesZH[d.primaryLane] + "后绕" + laneNamesZH[d.flankLane] + "切矿"
			} else {
				d.intentHint = tag + "斥候试探" + laneNamesZH[d.primaryLane] + "，伏兵将从" + laneNamesZH[d.flankLane] + "突袭"
			}
		case tacticConcentrateBreach:
			d.intentHint = tag + "锁定" + laneNamesZH[d.primaryLane] + "薄弱防线，集中兵力强行破点"
		case tacticSiegePush:
			d.intentHint = tag + "重装前排推进" + laneNamesZH[d.primaryLane] + "，远程压制炮塔与愈阵"
		case tacticPincerSplit:
			d.intentHint = tag + laneNamesZH[d.primaryLane] + "与" + laneNamesZH[d.flankLane] + "双翼夹击，拉扯防线"
		}
	}

	d.pendingSpawns = d.buildEchelons(wave, count)
}

func (d *enemyDirector) buildEchelons(wave, count int) []pendingSpawn {
	if count < 1 {
		count = 1
	}
	spawns := make([]pendingSpawn, 0, count)
	hasBoss := wave%5 == 0

	// Echelon 0 (t=0s): 1-2 vanguard/scouts immediately telegraph intent and guarantee len(enemies)>0.
	scoutCount := 1
	if count >= 5 {
		scoutCount = 2
	}
	for i := 0; i < scoutCount && len(spawns) < count; i++ {
		uType := "dagger"
		if d.activeTactic == tacticSiegePush && wave >= 2 && i == 0 {
			uType = "merui"
		}
		spawns = append(spawns, pendingSpawn{
			delay:    0.0,
			unitType: uType,
			lane:     d.primaryLane,
			role:     aiStateScout,
			offset:   float64(i)*1.8 - 0.9,
		})
	}

	remaining := count - len(spawns)
	if hasBoss && remaining > 0 {
		remaining--
	}

	// Split remaining units between Echelon 1 (main push at ~1.6s) and Echelon 2 (flank/follow-up at ~3.0s).
	mainCount := (remaining + 1) / 2
	flankCount := remaining - mainCount

	for i := 0; i < mainCount; i++ {
		uType := d.pickUnitForRole(wave, false, i)
		spawns = append(spawns, pendingSpawn{
			delay:    1.5 + float64(i%2)*0.35,
			unitType: uType,
			lane:     d.primaryLane,
			role:     aiStateAdvance,
			offset:   (float64(i) - float64(mainCount-1)/2.0) * 1.5,
		})
	}

	if hasBoss {
		spawns = append(spawns, pendingSpawn{
			delay:    1.4,
			unitType: "fortress",
			lane:     d.primaryLane,
			role:     aiStateAdvance,
			offset:   0,
		})
	}

	e2Lane := d.primaryLane
	if d.activeTactic == tacticProbeFlank || d.activeTactic == tacticPincerSplit {
		e2Lane = d.flankLane
	}
	for i := 0; i < flankCount; i++ {
		uType := d.pickUnitForRole(wave, e2Lane == d.flankLane, i)
		spawns = append(spawns, pendingSpawn{
			delay:    2.8 + float64(i%2)*0.4,
			unitType: uType,
			lane:     e2Lane,
			role:     aiStateScout,
			offset:   (float64(i) - float64(flankCount-1)/2.0) * 1.6,
		})
	}
	return spawns
}

func (d *enemyDirector) pickUnitForRole(wave int, isFlank bool, idx int) string {
	if isFlank {
		if wave >= 3 && idx%3 == 2 {
			return "flare"
		}
		if d.persona == personaRaider || idx%2 == 0 {
			return "crawler"
		}
		return "dagger"
	}
	if wave >= 3 && idx%4 == 2 {
		return "flare"
	}
	switch d.persona {
	case personaSiege:
		if wave >= 2 || idx%2 == 1 {
			return "merui"
		}
		return "dagger"
	case personaRaider:
		if idx%3 == 0 {
			return "crawler"
		}
		if wave >= 2 && idx%3 == 1 {
			return "merui"
		}
		return "dagger"
	default: // personaBreaker
		if idx%3 == 0 {
			return "crawler"
		}
		if idx%3 == 1 && wave >= 2 {
			return "merui"
		}
		return "dagger"
	}
}

func (d *enemyDirector) previewNextWave(nextWave int) string {
	if nextWave <= 0 {
		return ""
	}
	laneNames := []string{"西", "东", "北", "南"}
	laneName := "西"
	if nextWave > 1 && d != nil && d.primaryLane >= 0 && d.primaryLane < len(laneNames) {
		laneName = laneNames[d.primaryLane]
	}
	tags := make([]string, 0, 3)
	if nextWave >= 3 {
		tags = append(tags, "飞蠓空袭(散射/雷枢)")
	}
	if nextWave >= 2 {
		tags = append(tags, "重甲(电弧破甲)")
	}
	if nextWave%5 == 0 {
		tags = append(tags, "重装巨兽Boss")
	}
	if len(tags) == 0 {
		return fmt.Sprintf("第%d波 · %s路轻装试探", nextWave, laneName)
	}
	return fmt.Sprintf("第%d波 · %s路 · %s", nextWave, laneName, strings.Join(tags, "+"))
}

func spawnPointForLane(lane int, offset float64) (float64, float64) {
	switch lane {
	case laneWest:
		return 1.0, clamp(float64(CoreTileY)+offset, 2.0, GridHeight-3.0)
	case laneEast:
		return float64(GridWidth - 2), clamp(float64(CoreTileY)+offset, 2.0, GridHeight-3.0)
	case laneNorth:
		return clamp(float64(CoreTileX)+offset, 3.0, GridWidth-4.0), float64(GridHeight - 2)
	default: // laneSouth
		return clamp(float64(CoreTileX)+offset, 3.0, GridWidth-4.0), 1.0
	}
}

func (r *Room) spawnEnemyFromPlanLocked(ps pendingSpawn) {
	def, ok := EnemyCatalog[ps.unitType]
	if !ok {
		def = EnemyCatalog["dagger"]
	}
	id := r.nextEntityID
	r.nextEntityID++
	waveScale := 1.0 + 0.14*float64(r.wave-1)
	if r.wave >= 3 {
		waveScale = math.Pow(1.13, float64(r.wave-1))
	}
	hp := int(math.Round(float64(def.MaxHP) * waveScale * r.enemyHPMult))
	sx, sy := spawnPointForLane(ps.lane, ps.offset)
	shield := 0.0
	if r.weeklyAffixID == 1 { // Metal week: 10% opening armor shield
		shield = float64(hp) * 0.10
	}
	strafe := 1.0
	if id%2 == 1 {
		strafe = -1.0
	}
	r.enemies[id] = &enemyEnt{
		EnemyState: protocol.EnemyState{
			ID:        id,
			UnitType:  def.Type,
			SpriteKey: def.SpriteKey,
			X:         sx,
			Y:         sy,
			HP:        hp,
			MaxHP:     hp,
			Armor:     def.Armor,
			IsBoss:    def.IsBoss,
			IsFlying:  def.IsFlying,
		},
		def:         def,
		armorShield: shield,
		aiState:     ps.role,
		lane:        ps.lane,
		strafeDir:   strafe,
	}
}

func (r *Room) tickPendingSpawnsLocked(dt float64) {
	if r.director == nil || len(r.director.pendingSpawns) == 0 {
		return
	}
	kept := r.director.pendingSpawns[:0]
	for _, ps := range r.director.pendingSpawns {
		ps.delay -= dt
		if ps.delay <= 0 {
			r.spawnEnemyFromPlanLocked(ps)
		} else {
			kept = append(kept, ps)
		}
	}
	r.director.pendingSpawns = kept
}

func (r *Room) buildingCoveredByShieldLocked(b *buildingEnt) bool {
	for _, sb := range r.buildings {
		if BlockCatalog[sb.BlockType].IsShield && sb.shieldPool > 15 {
			if dist(float64(sb.TileX), float64(sb.TileY), float64(b.TileX), float64(b.TileY)) <= BlockCatalog["force-projector"].Range {
				return true
			}
		}
	}
	return false
}

// chooseEnemyTargetLocked scores candidate buildings by unit role, commander persona, and combat memory
// instead of blindly attacking the geometrically nearest tile.
func (r *Room) chooseEnemyTargetLocked(e *enemyEnt) *buildingEnt {
	if len(r.buildings) == 0 {
		return nil
	}
	agg := waveAggression(r.wave)
	persona := personaSiege
	if r.director != nil {
		persona = r.director.persona
	}

	hasShields := false
	for _, b := range r.buildings {
		if BlockCatalog[b.BlockType].IsShield && b.shieldPool > 1 {
			hasShields = true
			break
		}
	}

	type cand struct {
		b     *buildingEnt
		score float64
	}
	cands := make([]cand, 0, len(r.buildings))
	for _, b := range r.buildings {
		d := dist(e.X, e.Y, float64(b.TileX), float64(b.TileY))
		def := BlockCatalog[b.BlockType]
		score := 12.0 / (1.0 + d*0.35)

		// Role-based target priorities (ramped by waveAggression so wave 1 stays fair).
		switch e.UnitType {
		case "crawler":
			if def.IsDrill || def.IsPowerNode || def.IsKiln {
				score += 4.2 * agg
			} else if b.BlockType == "copper-wall" {
				score -= 2.2 * agg
			}
		case "merui":
			if def.IsRegen || def.Damage > 0 {
				score += 3.6 * agg
			}
			if b.BlockType == "copper-wall" {
				score -= 1.8 * agg
			}
		case "fortress":
			if def.Damage > 0 || b.BlockType == "core-shard" {
				score += 2.8
			}
		default: // dagger
			if b.HP*100 < b.MaxHP*65 {
				score += 2.0 * agg // Opportunistic focus on damaged buildings
			}
		}

		// Persona bias
		switch persona {
		case personaRaider:
			if def.IsDrill || def.IsPowerNode || def.IsKiln {
				score += 2.8 * agg
			}
		case personaSiege:
			if def.IsRegen || def.IsShield || def.Damage > 0 {
				score += 2.2 * agg
			}
		case personaBreaker:
			if b.BlockType == "core-shard" {
				score += 3.0 * agg
			}
			if r.director != nil && r.director.heatAt(&r.director.breachHeat, float64(b.TileX), float64(b.TileY)) > 15 {
				score += 2.4 * agg
			}
		}

		// Avoid shooting into active force-projector shields if unshielded targets are nearby.
		if hasShields && !def.IsShield && r.buildingCoveredByShieldLocked(b) {
			score -= 2.0 * agg
		}
		if r.director != nil && e.UnitType != "fortress" {
			// Mild aversion to observed killboxes along approach.
			midX := (e.X + float64(b.TileX)) * 0.5
			midY := (e.Y + float64(b.TileY)) * 0.5
			score -= math.Min(3.5, r.director.heatAt(&r.director.dangerHeat, midX, midY)*0.04) * agg
		}
		cands = append(cands, cand{b: b, score: score})
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].b.ID < cands[j].b.ID
	})
	topK := 3
	if len(cands) < topK {
		topK = len(cands)
	}
	if r.director == nil || topK == 1 {
		return cands[0].b
	}
	topScores := make([]float64, topK)
	for i := 0; i < topK; i++ {
		topScores[i] = cands[i].score
	}
	return cands[r.director.softmaxPick(topScores, 0.45)].b
}

func (r *Room) stepEnemyAILocked(e *enemyEnt, dt float64) {
	if e.WeaponHeat > 0 {
		e.WeaponHeat = math.Max(0, e.WeaponHeat-dt*1.2)
	}
	if e.thinkTimer > 0 {
		e.thinkTimer -= dt
	}
	if e.commitTimer > 0 {
		e.commitTimer -= dt
	}

	targetB := r.buildings[e.targetID]
	needRethink := targetB == nil || (e.thinkTimer <= 0 && (e.commitTimer <= 0 || e.interrupted))
	if needRethink {
		targetB = r.chooseEnemyTargetLocked(e)
		if targetB != nil {
			e.targetID = targetB.ID
		} else {
			e.targetID = 0
		}
		// Human reaction cadence (~0.55–0.75s) + commitment lock (3.0–5.0s) prevent robotic twitching.
		e.thinkTimer = 0.55
		e.commitTimer = 3.2
		if r.director != nil {
			e.thinkTimer += r.director.rng.Float64() * 0.20
			e.commitTimer += r.director.rng.Float64() * 1.80
		}
		e.interrupted = false
	}
	if targetB == nil {
		return
	}

	tx, ty := float64(targetB.TileX), float64(targetB.TileY)
	d := dist(e.X, e.Y, tx, ty)

	// Mini-FSM state transition
	switch {
	case targetB.BlockType == "core-shard" || e.HP*100 <= e.MaxHP*30:
		e.aiState = aiStateCommit
	case d <= e.def.Range*1.05 && (e.UnitType == "merui" || e.UnitType == "fortress"):
		e.aiState = aiStateSkirmish
	case e.aiState == aiStateScout && d < 6.0:
		e.aiState = aiStateAdvance
	}

	// Movement: forward + optional heat-gradient flank curve + subtle ally separation.
	// shortcut: local heat-gradient steering instead of grid A*, upgrade if maps add solid terrain walls.
	if d > e.def.Range*0.85 {
		dx, dy := (tx-e.X)/d, (ty-e.Y)/d
		perpX, perpY := -dy, dx

		if r.director != nil && e.aiState != aiStateCommit && e.UnitType != "fortress" && d > e.def.Range*1.2 {
			leftHeat := r.director.heatAt(&r.director.dangerHeat, e.X+(dx+perpX)*1.6, e.Y+(dy+perpY)*1.6)
			rightHeat := r.director.heatAt(&r.director.dangerHeat, e.X+(dx-perpX)*1.6, e.Y+(dy-perpY)*1.6)
			diff := clamp((rightHeat-leftHeat)/60.0, -0.45, 0.45)
			dx += perpX * diff
			dy += perpY * diff
		}
		// Light ally separation so units fan out instead of stacking on a single pixel.
		sepX, sepY := 0.0, 0.0
		for _, other := range r.enemies {
			if other.ID == e.ID {
				continue
			}
			od := dist(e.X, e.Y, other.X, other.Y)
			if od > 0.01 && od < 0.85 {
				sepX += (e.X - other.X) / od * (0.85 - od) * 0.45
				sepY += (e.Y - other.Y) / od * (0.85 - od) * 0.45
			}
		}
		dx += sepX
		dy += sepY
		norm := math.Hypot(dx, dy)
		speed := e.def.Speed
		if r.weeklyAffixID == 3 { // Water week: +10% enemy movement cadence
			speed *= 1.10
		}
		if norm > 0.001 {
			e.X = clamp(e.X+(dx/norm)*speed*dt, 0.5, GridWidth-1.5)
			e.Y = clamp(e.Y+(dy/norm)*speed*dt, 0.5, GridHeight-1.5)
		}
	} else if e.aiState == aiStateSkirmish && e.UnitType == "merui" {
		// Ranged merui subtly sidesteps while firing against shielded or contested zones.
		if r.buildingCoveredByShieldLocked(targetB) || (r.director != nil && r.director.heatAt(&r.director.dangerHeat, e.X, e.Y) > 25) {
			if d > 0.01 {
				perpX, perpY := -(ty-e.Y)/d, (tx-e.X)/d
				e.X = clamp(e.X+perpX*e.strafeDir*e.def.Speed*0.35*dt, 0.5, GridWidth-1.5)
				e.Y = clamp(e.Y+perpY*e.strafeDir*e.def.Speed*0.35*dt, 0.5, GridHeight-1.5)
			}
		}
	}

	if r.weeklyAffixID == 2 && e.IsBoss && r.wave%2 == 0 && r.tick%5 == 0 && e.HP > 0 && e.HP < e.MaxHP {
		e.HP++
	}

	if e.fireTimer > 0 {
		e.fireTimer -= dt
	}
	d = dist(e.X, e.Y, tx, ty)
	if d <= e.def.Range && e.fireTimer <= 0 {
		e.fireTimer = e.def.FireCooldown
		if e.UnitType == "merui" {
			e.WeaponHeat = 1.0 // Triggers merui-weapon-heat.png glow layer
		}
		r.spawnProjectileLocked(e.def.ProjectileType, e.X, e.Y, tx, ty, e.def.Damage, true)
	}
}

// SetTacticAdvisor installs an optional async wave-gap advisor (safe for nil to use local-only AI).
func (r *Room) SetTacticAdvisor(advisor TacticAdvisor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.advisor = advisor
}

// requestAsyncWaveAdviceLocked fires at most one bounded goroutine during the paused encounter window.
func (r *Room) requestAsyncWaveAdviceLocked() {
	if r.advisor == nil || r.director == nil {
		return
	}
	nextWave := r.wave + 1
	danger, breach := r.director.laneStats()
	turrets, drills := 0, 0
	for _, b := range r.buildings {
		def := BlockCatalog[b.BlockType]
		if def.Damage > 0 {
			turrets++
		} else if def.IsDrill {
			drills++
		}
	}
	coreRatio := 1.0
	if r.coreMaxHP > 0 {
		coreRatio = float64(r.coreHP) / float64(r.coreMaxHP)
	}
	summary := WaveSummary{
		RoomID:      r.id,
		NextWave:    nextWave,
		Persona:     r.director.persona,
		LaneDanger:  danger,
		LaneBreach:  breach,
		CoreHPRatio: coreRatio,
		TurretCount: turrets,
		DrillCount:  drills,
	}
	adv := r.advisor
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), advisorTimeout)
		defer cancel()
		advice, err := adv.Advise(ctx, summary)
		if err != nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.phase == "victory" || r.phase == "defeat" || r.director == nil {
			return
		}
		// Strict stale-state guard: discard advice if wave has already started or moved on.
		if advice.Wave != r.wave+1 || !isValidTacticID(advice.TacticID) {
			return
		}
		cp := advice
		r.director.pendingAdvice = &cp
	}()
}
