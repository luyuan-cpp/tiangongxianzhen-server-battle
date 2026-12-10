package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// JoinTicket is issued by server-platform and verified by server-battle.
// Fair-play hard invariant: CombatBonus MUST always be 0.
type JoinTicket struct {
	RoomID          string `json:"room_id"`
	PlayerID        string `json:"player_id"`
	Nickname        string `json:"nickname"`
	SkinID          string `json:"skin_id"`
	RoomThemeID     string `json:"room_theme_id"`
	TurretVfxID     string `json:"turret_vfx_id"`
	BuildBeamID     string `json:"build_beam_id"`
	VoicePackID     string `json:"voice_pack_id"`
	BlueprintSealID string `json:"blueprint_seal_id"`
	IsSpectator     bool   `json:"is_spectator"`
	IsFriendPass    bool   `json:"is_friend_pass"`
	CombatBonus     int    `json:"combat_bonus"`
	ExpiresUnix     int64  `json:"expires_unix"`
	IsReconnect     bool   `json:"is_reconnect"`
}

func SignTicket(t JoinTicket, secret string) (string, error) {
	if t.CombatBonus != 0 {
		return "", errors.New("fairplay violation: join ticket combat_bonus must be 0")
	}
	payload, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(enc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return enc + "." + sig, nil
}

func VerifyTicket(token string, secret string, now time.Time) (JoinTicket, error) {
	var t JoinTicket
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return t, errors.New("invalid ticket format")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0]))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return t, errors.New("invalid ticket signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, err
	}
	if t.CombatBonus != 0 {
		return t, errors.New("fairplay violation: non-zero combat_bonus rejected")
	}
	if t.ExpiresUnix > 0 && now.Unix() > t.ExpiresUnix {
		return t, errors.New("ticket expired")
	}
	if t.RoomID == "" || t.PlayerID == "" {
		return t, errors.New("ticket missing room_id or player_id")
	}
	return t, nil
}

func SignBodyHex(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func VerifyBodyHex(body []byte, sig string, secret string) bool {
	if sig == "" {
		return false
	}
	expected := SignBodyHex(body, secret)
	return hmac.Equal([]byte(sig), []byte(expected))
}

type BlueprintBlock struct {
	DX        int    `json:"dx"`
	DY        int    `json:"dy"`
	BlockType string `json:"block_type"`
	Rotation  int    `json:"rotation"`
}

type PuzzleRoomSpec struct {
	PuzzleID       string           `json:"puzzle_id"`
	Title          string           `json:"title"`
	SpecRevision   int              `json:"spec_revision"`
	IsAuthorVerify bool             `json:"is_author_verify"`
	StartCopper    int              `json:"start_copper"`
	StartLead      int              `json:"start_lead"`
	MaxWaves       int              `json:"max_waves"`
	PresetBlocks   []BlueprintBlock `json:"preset_blocks"`
	WaveEnemies    []string         `json:"wave_enemies"`
}

type ReplayEvent struct {
	Tick        int    `json:"tick"`
	PlayerID    string `json:"player_id"`
	Type        string `json:"type"`
	BlockType   string `json:"block_type,omitempty"`
	TileX       int    `json:"tile_x,omitempty"`
	TileY       int    `json:"tile_y,omitempty"`
	EndTileX    int    `json:"end_tile_x,omitempty"`
	EndTileY    int    `json:"end_tile_y,omitempty"`
	BlueprintID string `json:"blueprint_id,omitempty"`
	SkillID     string `json:"skill_id,omitempty"`
	ChoiceID    string `json:"choice_id,omitempty"`
}

type CheerBroadcast struct {
	PlayerID string `json:"player_id"`
	Nickname string `json:"nickname"`
	CheerID  string `json:"cheer_id"`
	Tick     int    `json:"tick"`
}

type RoomPlayerSeed struct {
	PlayerID        string `json:"player_id"`
	Nickname        string `json:"nickname"`
	SkinID          string `json:"skin_id"`
	RoomThemeID     string `json:"room_theme_id"`
	TurretVfxID     string `json:"turret_vfx_id"`
	BuildBeamID     string `json:"build_beam_id"`
	VoicePackID     string `json:"voice_pack_id"`
	BlueprintSealID string `json:"blueprint_seal_id"`
	IsFriendPass    bool   `json:"is_friend_pass"`
	Skill1ID        string `json:"skill_1_id"`
	Skill2ID        string `json:"skill_2_id"`
	SealID          string `json:"seal_id"`
	CombatBonus     int    `json:"combat_bonus"`
	IsBot           bool   `json:"is_bot,omitempty"`
	BotPersona      string `json:"bot_persona,omitempty"`
}

type CreateRoomRequest struct {
	RoomID              string           `json:"room_id"`
	RoomCode            string           `json:"room_code"`
	Mode                string           `json:"mode"`   // standard | endless | puzzle
	MapID               string           `json:"map_id"` // default_spirit_valley | jade_spring_realm | artisan_foundry
	MaxWaves            int              `json:"max_waves"`
	ExtraRerolls        int              `json:"extra_rerolls"`   // Bounded [0..1] from voluntary ad / ad-free card
	WeeklyAffixID       int              `json:"weekly_affix_id"` // Frozen 1..5 Wuxing affix (0 = none)
	SeasonID            int              `json:"season_id"`       // Active season theme 1..10
	VowMask             int              `json:"vow_mask"`        // Bitmask [0..15]: 1=no_support, 2=lean_ore, 4=tight_waves, 8=no_skills
	PuzzleSpec          *PuzzleRoomSpec  `json:"puzzle_spec,omitempty"`
	Affixes             []string         `json:"affixes"`
	SharedThemeID       string           `json:"shared_theme_id"`
	SharedMapSkinID     string           `json:"shared_map_skin_id"`
	PlatformCallbackURL string           `json:"platform_callback_url"`
	Players             []RoomPlayerSeed `json:"players"`
}

type CreateRoomResponse struct {
	OK              bool   `json:"ok"`
	RoomID          string `json:"room_id"`
	RoomCode        string `json:"room_code"`
	MapID           string `json:"map_id"`
	WSPath          string `json:"ws_path"`
	SharedThemeID   string `json:"shared_theme_id"`
	SharedMapSkinID string `json:"shared_map_skin_id"`
	CombatBonus     int    `json:"combat_bonus"`
}

// ClientMessage is sent from Unity/WebGL clients over WSS/WS.
type ClientMessage struct {
	Type            string           `json:"type"` // move_builder | place_block | remove_block | auto_route_conveyor | deploy_blueprint | deploy_custom_blueprint | cast_skill | cast_firework | spectate_cheer | start_wave | choose_encounter | reroll_encounter | skip_encounter | send_emote | finish_extract | ping
	Seq             int              `json:"seq"`
	X               float64          `json:"x"`
	Y               float64          `json:"y"`
	TileX           int              `json:"tile_x"`
	TileY           int              `json:"tile_y"`
	EndTileX        int              `json:"end_tile_x"`
	EndTileY        int              `json:"end_tile_y"`
	BlockType       string           `json:"block_type"`
	Rotation        int              `json:"rotation"`
	BlueprintID     string           `json:"blueprint_id"`
	BlueprintSealID string           `json:"blueprint_seal_id"`
	CustomBlocks    []BlueprintBlock `json:"custom_blocks"`
	SkillID         string           `json:"skill_id"`
	ChoiceID        string           `json:"choice_id"`
	EmoteID         string           `json:"emote_id"`
	CheerID         string           `json:"cheer_id"`
	ClientMs        int64            `json:"client_ms"`
}

type ResourceEntry struct {
	ItemID string `json:"item_id"`
	Amount int    `json:"amount"`
}

type PlayerState struct {
	PlayerID          string  `json:"player_id"`
	Nickname          string  `json:"nickname"`
	SkinID            string  `json:"skin_id"`
	TurretVfxID       string  `json:"turret_vfx_id"`
	BuildBeamID       string  `json:"build_beam_id"`
	VoicePackID       string  `json:"voice_pack_id"`
	BlueprintSealID   string  `json:"blueprint_seal_id"`
	IsFriendPass      bool    `json:"is_friend_pass"`
	Online            bool    `json:"online"`
	IsBot             bool    `json:"is_bot"`
	BotPersona        string  `json:"bot_persona"`
	X                 float64 `json:"x"`
	Y                 float64 `json:"y"`
	BuiltCount        int     `json:"built_count"`
	KillsAssist       int     `json:"kills_assist"`
	Skill1ID          string  `json:"skill_1_id"`
	Skill1CD          float64 `json:"skill_1_cd"`
	Skill2ID          string  `json:"skill_2_id"`
	Skill2CD          float64 `json:"skill_2_cd"`
	SealID            string  `json:"seal_id"`
	ResonanceTriggers int     `json:"resonance_triggers"`
	CombatBonus       int     `json:"combat_bonus"`
}

type BuildingState struct {
	ID          int     `json:"id"`
	BlockType   string  `json:"block_type"`
	SpriteKey   string  `json:"sprite_key"`
	TileX       int     `json:"tile_x"`
	TileY       int     `json:"tile_y"`
	Rotation    int     `json:"rotation"`
	HP          int     `json:"hp"`
	MaxHP       int     `json:"max_hp"`
	Powered     bool    `json:"powered"`
	SynergyTag  string  `json:"synergy_tag"` // lihuo_forged | chain_ready | ""
	PulseAlpha  float64 `json:"pulse_alpha"` // Drives regen-projector-glow.png
	ShieldLoad  float64 `json:"shield_load"` // Drives force-projector shield visuals
	OwnerID     string  `json:"owner_id"`
	OwnerVfxID  string  `json:"owner_vfx_id"`  // Personal construction cosmetic layer (0 combat bonus)
	OwnerSealID string  `json:"owner_seal_id"` // Master blueprint signature seal (0 combat bonus)
}

type EnemyState struct {
	ID         int     `json:"id"`
	UnitType   string  `json:"unit_type"`
	SpriteKey  string  `json:"sprite_key"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	HP         int     `json:"hp"`
	MaxHP      int     `json:"max_hp"`
	Armor      int     `json:"armor"`
	IsFlying   bool    `json:"is_flying"`
	WeaponHeat float64 `json:"weapon_heat"` // Drives merui-weapon-heat.png
	IsBoss     bool    `json:"is_boss"`
}

type ProjectileState struct {
	ID             int     `json:"id"`
	ProjectileType string  `json:"projectile_type"`
	FrontSpriteKey string  `json:"front_sprite_key"`
	BackSpriteKey  string  `json:"back_sprite_key"`
	X              float64 `json:"x"`
	Y              float64 `json:"y"`
	AngleDeg       float64 `json:"angle_deg"`
	FromEnemy      bool    `json:"from_enemy"`
	OwnerVfxID     string  `json:"owner_vfx_id"`
}

type EncounterOption struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	IconKey     string `json:"icon_key"`
}

type EncounterState struct {
	Active          bool              `json:"active"`
	RerollsLeft     int               `json:"rerolls_left"`
	SkipCopperBonus int               `json:"skip_copper_bonus"`
	SkipLeadBonus   int               `json:"skip_lead_bonus"`
	Options         []EncounterOption `json:"options"`
}

type EmoteBroadcast struct {
	PlayerID string `json:"player_id"`
	Nickname string `json:"nickname"`
	EmoteID  string `json:"emote_id"`
	Tick     int    `json:"tick"`
}

type PlayerSettlement struct {
	PlayerID     string `json:"player_id"`
	Nickname     string `json:"nickname"`
	BuiltCount   int    `json:"built_count"`
	KillsAssist  int    `json:"kills_assist"`
	PassXPEarned int    `json:"pass_xp_earned"`
	SpiritJade   int    `json:"spirit_jade"`
}

type SettlementSummary struct {
	Settled         bool               `json:"settled"`
	Victory         bool               `json:"victory"`
	WavesCleared    int                `json:"waves_cleared"`
	EnemiesSlain    int                `json:"enemies_slain"`
	DurationSec     int                `json:"duration_sec"`
	MapID           string             `json:"map_id"`
	VowMask         int                `json:"vow_mask"`
	PuzzleID        string             `json:"puzzle_id"`
	CopperSpent     int                `json:"copper_spent"`
	SynergyTriggers int                `json:"synergy_triggers"`
	SharedThemeID   string             `json:"shared_theme_id"`
	SharedMapSkinID string             `json:"shared_map_skin_id"`
	Players         []PlayerSettlement `json:"players"`
}

type SettlementCallback struct {
	RoomID          string             `json:"room_id"`
	RoomCode        string             `json:"room_code"`
	Mode            string             `json:"mode"`
	MapID           string             `json:"map_id"`
	Victory         bool               `json:"victory"`
	WavesCleared    int                `json:"waves_cleared"`
	Endless         bool               `json:"endless"`
	EnemiesSlain    int                `json:"enemies_slain"`
	DurationSec     int                `json:"duration_sec"`
	VowMask         int                `json:"vow_mask"`
	WeeklyAffixID   int                `json:"weekly_affix_id"`
	PuzzleID        string             `json:"puzzle_id"`
	PuzzleRevision  int                `json:"puzzle_revision"`
	IsAuthorVerify  bool               `json:"is_author_verify"`
	CopperSpent     int                `json:"copper_spent"`
	SynergyTriggers int                `json:"synergy_triggers"`
	SolvedBlocks    []BlueprintBlock   `json:"solved_blocks"`
	ReplayEvents    []ReplayEvent      `json:"replay_events"`
	SharedThemeID   string             `json:"shared_theme_id"`
	SharedMapSkinID string             `json:"shared_map_skin_id"`
	CombatBonus     int                `json:"combat_bonus"`
	Players         []PlayerSettlement `json:"players"`
}

// ServerSnapshot uses strictly flat structs & arrays for Unity JsonUtility compatibility.
type ServerSnapshot struct {
	Type            string            `json:"type"` // snapshot | pong | error
	RoomID          string            `json:"room_id"`
	RoomCode        string            `json:"room_code"`
	Mode            string            `json:"mode"`
	MapID           string            `json:"map_id"`
	WeeklyAffixID   int               `json:"weekly_affix_id"`
	SeasonID        int               `json:"season_id"`
	VowMask         int               `json:"vow_mask"`
	PuzzleID        string            `json:"puzzle_id"`
	SpectatorCount  int               `json:"spectator_count"`
	SynergyTriggers int               `json:"synergy_triggers"`
	Tick            int               `json:"tick"`
	Phase           string            `json:"phase"` // prep | wave | encounter | victory | defeat
	Wave            int               `json:"wave"`
	MaxWaves        int               `json:"max_waves"`
	Endless         bool              `json:"endless"`
	GridWidth       int               `json:"grid_width"`
	GridHeight      int               `json:"grid_height"`
	CoreHP          int               `json:"core_hp"`
	CoreMaxHP       int               `json:"core_max_hp"`
	SharedThemeID   string            `json:"shared_theme_id"`
	SharedMapSkinID string            `json:"shared_map_skin_id"`
	LastSkillEvent  string            `json:"last_skill_event"`
	LastFireworkBy  string            `json:"last_firework_by"`
	LastVoiceCue    string            `json:"last_voice_cue"`
	NextWavePreview string            `json:"next_wave_preview"`
	AiPersona       string            `json:"ai_persona"`
	AiTactic        string            `json:"ai_tactic"`
	AiIntentHint    string            `json:"ai_intent_hint"`
	CombatBonus     int               `json:"combat_bonus"`
	ServerMs        int64             `json:"server_ms"`
	EchoClientMs    int64             `json:"echo_client_ms"`
	ErrorMessage    string            `json:"error_message"`
	Affixes         []string          `json:"affixes"`
	ActiveBuffs     []string          `json:"active_buffs"`
	Resources       []ResourceEntry   `json:"resources"`
	Players         []PlayerState     `json:"players"`
	Buildings       []BuildingState   `json:"buildings"`
	Enemies         []EnemyState      `json:"enemies"`
	Projectiles     []ProjectileState `json:"projectiles"`
	Encounter       EncounterState    `json:"encounter"`
	LastEmote       EmoteBroadcast    `json:"last_emote"`
	LastCheer       CheerBroadcast    `json:"last_cheer"`
	Settlement      SettlementSummary `json:"settlement"`
}
