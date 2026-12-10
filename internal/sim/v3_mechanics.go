package sim

import (
	"errors"
	"math"
	"sort"

	"github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"
)

// Trial Vow bitmask flags (Xuanming trial-journal-v3: structural challenge restrictions, zero P2W)
const (
	VowNoSupport  = 1 << 0 // Bit 0: Disable regen-projector & force-projector
	VowLeanOre    = 1 << 1 // Bit 1: Half starting ore, +30% drill mining speed
	VowTightWaves = 1 << 2 // Bit 2: 40% tighter wave prep timers
	VowNoSkills   = 1 << 3 // Bit 3: Disable commander active skills (pure array engineering)
	VowMaskMax    = 0x0F
)

const (
	maxReplayEvents  = 512
	maxCustomBPSize  = 24
	maxAutoRouteStep = 36
)

var allowedSpectateCheers = map[string]bool{
	"cheer_wealth":   true,
	"cheer_steady":   true,
	"cheer_clutch":   true,
	"cheer_synergy":  true,
	"cheer_firework": true,
	"cheer_gg":       true,
}

func (r *Room) hasVow(bit int) bool {
	return (r.vowMask & bit) != 0
}

func (r *Room) recordReplayLocked(ev protocol.ReplayEvent) {
	if len(r.replayEvents) >= maxReplayEvents {
		return
	}
	ev.Tick = r.tick
	r.replayEvents = append(r.replayEvents, ev)
}

func (r *Room) SetSpectatorCount(n int) {
	r.mu.Lock()
	r.spectatorCount = n
	r.mu.Unlock()
}

// HandleSpectatorMessage enforces strict read-only gameplay isolation while enabling safe cheers and party fireworks.
func (r *Room) HandleSpectatorMessage(ticket protocol.JoinTicket, msg protocol.ClientMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch msg.Type {
	case "spectate_cheer":
		cid := msg.CheerID
		if !allowedSpectateCheers[cid] {
			cid = "cheer_steady"
		}
		r.lastCheer = protocol.CheerBroadcast{
			PlayerID: ticket.PlayerID,
			Nickname: ticket.Nickname,
			CheerID:  cid,
			Tick:     r.tick,
		}
		return nil
	case "cast_firework":
		r.lastFireworkBy = ticket.Nickname + "(观战应援)"
		r.lastVoiceCue = "观战道友放烟花助威：招财纳福，稳守仙核！"
		return nil
	default:
		return errors.New("spectators are read-only")
	}
}

// applyWuxingSynergiesLocked marks adjacent architectural combos (zero extra block bloat, deep array design):
// - Any turret orthogonally adjacent to a kiln gains "lihuo_forged" (+20% damage & burn DoT)
// - Any arc turret powered by a power-node gains "chain_ready" (chain lightning on vulnerable/burning foes)
func (r *Room) applyWuxingSynergiesLocked() {
	for _, b := range r.buildings {
		b.SynergyTag = ""
		def := BlockCatalog[b.BlockType]
		if def.Damage <= 0 {
			continue
		}
		// Check 4-neighbor kiln adjacency for Lihuo Forged synergy
		neighbors := [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
		for _, off := range neighbors {
			if nid, ok := r.occupied[[2]int{b.TileX + off[0], b.TileY + off[1]}]; ok {
				if nb := r.buildings[nid]; nb != nil && BlockCatalog[nb.BlockType].IsKiln {
					b.SynergyTag = "lihuo_forged"
					break
				}
			}
		}
		if b.SynergyTag == "" && b.BlockType == "arc" && b.Powered {
			b.SynergyTag = "chain_ready"
		}
	}
}

// triggerCoopSkillComboLocked checks if a different teammate cast a different Wuxing skill within 4s & 6 tiles.
func (r *Room) triggerCoopSkillComboLocked(p *protocol.PlayerState, skillID string, tx, ty float64) bool {
	const comboWindowTicks = 80 // 4.0 seconds at 20Hz
	triggered := false
	if r.lastCastPlayerID != "" &&
		r.lastCastPlayerID != p.PlayerID &&
		r.lastCastSkillID != "" &&
		r.lastCastSkillID != skillID &&
		r.tick-r.lastCastTick <= comboWindowTicks &&
		dist(tx, ty, r.lastCastX, r.lastCastY) <= 6.5 {
		triggered = true
		r.synergyTriggers++
		r.copper += 25
		r.tempCoreShield += 120.0
		for _, e := range r.enemies {
			if dist(e.X, e.Y, tx, ty) <= 7.0 {
				e.HP -= 65
				e.vulnTimer = math.Max(e.vulnTimer, 5.0)
			}
		}
		r.lastSkillEvent = p.Nickname + "+" + r.lastCastNickname + ":WUXING_COMBO"
		r.lastVoiceCue = p.Nickname + " 与 " + r.lastCastNickname + " 触发五行相生合击！"
		// Reset combo window so a third rapid cast starts a new chain
		r.lastCastPlayerID = ""
		return true
	}
	r.lastCastPlayerID = p.PlayerID
	r.lastCastNickname = p.Nickname
	r.lastCastSkillID = skillID
	r.lastCastTick = r.tick
	r.lastCastX = tx
	r.lastCastY = ty
	return triggered
}

// autoRouteConveyorLocked finds the shortest free orthogonal conveyor path between (sx,sy) and (ex,ey)
// so mobile & minigame players can lay logistics lines in one drag/tap without tile-by-tile friction.
func (r *Room) autoRouteConveyorLocked(p *protocol.PlayerState, sx, sy, ex, ey int) error {
	if r.phase == "victory" || r.phase == "defeat" {
		return errors.New("match ended")
	}
	if sx < 0 || sx >= GridWidth || sy < 0 || sy >= GridHeight ||
		ex < 0 || ex >= GridWidth || ey < 0 || ey >= GridHeight {
		return errors.New("auto-route coordinates out of bounds")
	}
	if sx == ex && sy == ey {
		return r.placeBlockWithSealLocked(p, "conveyor", sx, sy, 0, "")
	}

	type node struct{ x, y int }
	start := node{sx, sy}
	goal := node{ex, ey}
	queue := []node{start}
	prev := map[node]node{start: {-1, -1}}
	dirs := [][2]int{{1, 0}, {0, 1}, {-1, 0}, {0, -1}}

	found := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == goal {
			found = true
			break
		}
		for _, d := range dirs {
			nx, ny := cur.x+d[0], cur.y+d[1]
			if nx < 0 || nx >= GridWidth || ny < 0 || ny >= GridHeight {
				continue
			}
			nxt := node{nx, ny}
			if _, seen := prev[nxt]; seen {
				continue
			}
			// Allow stepping on start or goal even if occupied by a drill/core; intermediate tiles must be free
			if nxt != goal {
				if _, occ := r.occupied[[2]int{nx, ny}]; occ {
					continue
				}
			}
			prev[nxt] = cur
			queue = append(queue, nxt)
		}
	}
	if !found {
		return errors.New("no clear conveyor route between tiles")
	}

	var path []node
	for cur := goal; cur.x >= 0; cur = prev[cur] {
		path = append(path, cur)
	}
	// Reverse to start -> goal
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	if len(path) > maxAutoRouteStep {
		path = path[:maxAutoRouteStep]
	}

	placed := 0
	for i, pt := range path {
		if _, occ := r.occupied[[2]int{pt.x, pt.y}]; occ {
			continue
		}
		rot := 0
		if i+1 < len(path) {
			dx, dy := path[i+1].x-pt.x, path[i+1].y-pt.y
			switch {
			case dx > 0:
				rot = 0
			case dy > 0:
				rot = 1
			case dx < 0:
				rot = 2
			case dy < 0:
				rot = 3
			}
		}
		if err := r.placeBlockWithSealLocked(p, "conveyor", pt.x, pt.y, rot, ""); err != nil {
			break
		}
		placed++
	}
	if placed == 0 {
		return errors.New("auto-route placed 0 conveyors (occupied or insufficient ore)")
	}
	r.recordReplayLocked(protocol.ReplayEvent{
		PlayerID: p.PlayerID, Type: "auto_route_conveyor", TileX: sx, TileY: sy, EndTileX: ex, EndTileY: ey,
	})
	return nil
}

// deployCustomBlueprintLocked places a shared TG-BP-* custom blueprint with optional cosmetic blueprint seal.
func (r *Room) deployCustomBlueprintLocked(p *protocol.PlayerState, originX, originY int, blocks []protocol.BlueprintBlock, sealID string) error {
	if len(blocks) == 0 || len(blocks) > maxCustomBPSize {
		return errors.New("custom blueprint must contain 1..24 blocks")
	}
	if sealID == "" {
		sealID = p.BlueprintSealID
	}
	placedAny := false
	for _, b := range blocks {
		if err := r.placeBlockWithSealLocked(p, b.BlockType, originX+b.DX, originY+b.DY, b.Rotation, sealID); err == nil {
			placedAny = true
		}
	}
	if !placedAny {
		return errors.New("custom blueprint placement failed (occupied or insufficient ore)")
	}
	r.recordReplayLocked(protocol.ReplayEvent{
		PlayerID: p.PlayerID, Type: "deploy_custom_blueprint", TileX: originX, TileY: originY,
	})
	return nil
}

func (r *Room) buildSolvedBlocksLocked() []protocol.BlueprintBlock {
	out := make([]protocol.BlueprintBlock, 0, len(r.buildings))
	for _, b := range r.buildings {
		if b.OwnerID == "system" || b.BlockType == "core-shard" {
			continue
		}
		out = append(out, protocol.BlueprintBlock{
			DX:        b.TileX - CoreTileX,
			DY:        b.TileY - CoreTileY,
			BlockType: b.BlockType,
			Rotation:  b.Rotation,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DX != out[j].DX {
			return out[i].DX < out[j].DX
		}
		return out[i].DY < out[j].DY
	})
	return out
}

func voiceCueForPlayer(p *protocol.PlayerState, event string) string {
	if p == nil || p.VoicePackID == "" {
		return ""
	}
	switch p.VoicePackID {
	case "voice_caishen_tongzi":
		switch event {
		case "skill":
			return p.Nickname + "【小财童】：元宝镇妖，发财发财！"
		case "core_hit":
			return p.Nickname + "【小财童】：别砸我聚宝盆啦！"
		case "firework":
			return p.Nickname + "【小财童】：恭喜发财，全队同喜！"
		}
	case "voice_luban_daotong":
		switch event {
		case "skill":
			return p.Nickname + "【鲁班道童】：阵眼归位，分毫不差！"
		case "core_hit":
			return p.Nickname + "【鲁班道童】：防线有缺口，速补阵墙！"
		case "firework":
			return p.Nickname + "【鲁班道童】：巧夺天工，礼炮齐鸣！"
		}
	}
	return ""
}
