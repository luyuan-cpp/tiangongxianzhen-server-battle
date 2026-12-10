package sim

import "github.com/luyuan-cpp/tiangongxianzhen-server-battle/internal/protocol"

type BlockDef struct {
	Type            string
	Name            string
	SpriteKey       string
	CopperCost      int
	LeadCost        int
	SiliconCost     int
	MaxHP           int
	Range           float64
	Damage          int
	FireCooldown    float64
	ProjectileType  string
	SplashRadius    float64
	AntiAirMult     float64
	ShieldBreakMult float64
	IsDrill         bool
	IsConveyor      bool
	IsPowerNode     bool
	IsRegen         bool
	IsShield        bool
	IsKiln          bool
}

type EnemyDef struct {
	Type           string
	SpriteKey      string
	MaxHP          int
	Armor          int
	Speed          float64
	Damage         int
	Range          float64
	FireCooldown   float64
	ProjectileType string
	IsBoss         bool
	IsFlying       bool
}

type ProjectileVisual struct {
	FrontSpriteKey string
	BackSpriteKey  string
	Speed          float64
}

type BlueprintPlacement struct {
	DX        int
	DY        int
	BlockType string
	Rotation  int
}

// BlockCatalog maps directly to delivered Tiangong-Xianzhen runtime sprites.
var BlockCatalog = map[string]BlockDef{
	"core-shard": {
		Type: "core-shard", Name: "天工仙核", SpriteKey: "blocks/storage/core-shard",
		MaxHP: 1200,
	},
	"mechanical-drill": {
		Type: "mechanical-drill", Name: "灵矿钻阵", SpriteKey: "blocks/drills/mechanical-drill",
		CopperCost: 18, LeadCost: 0, MaxHP: 140, IsDrill: true,
	},
	"conveyor": {
		Type: "conveyor", Name: "灵脉传送带", SpriteKey: "blocks/distribution/conveyors/conveyor-0-0",
		CopperCost: 4, LeadCost: 0, MaxHP: 60, IsConveyor: true,
	},
	"kiln": {
		Type: "kiln", Name: "炼器灵炉", SpriteKey: "blocks/production/kiln",
		CopperCost: 30, LeadCost: 20, MaxHP: 180, IsKiln: true,
	},
	"copper-wall": {
		Type: "copper-wall", Name: "玄铜护阵墙", SpriteKey: "blocks/walls/copper-wall",
		CopperCost: 12, LeadCost: 0, MaxHP: 360,
	},
	"power-node": {
		Type: "power-node", Name: "聚灵阵枢", SpriteKey: "blocks/power/power-node",
		CopperCost: 15, LeadCost: 10, MaxHP: 110, Range: 4.5, IsPowerNode: true,
	},
	"duo": {
		Type: "duo", Name: "双管灵弩塔", SpriteKey: "blocks/turrets/duo/duo-preview",
		CopperCost: 35, LeadCost: 0, SiliconCost: 0, MaxHP: 220, Range: 6.5, Damage: 14, FireCooldown: 0.45, ProjectileType: "bullet",
	},
	"scatter": {
		Type: "scatter", Name: "散花剑匣塔", SpriteKey: "blocks/turrets/scatter/scatter-preview",
		CopperCost: 40, LeadCost: 25, SiliconCost: 0, MaxHP: 240, Range: 7.5, Damage: 22, FireCooldown: 0.55, ProjectileType: "shell", AntiAirMult: 1.40,
	},
	"arc": {
		Type: "arc", Name: "引雷符塔", SpriteKey: "blocks/turrets/arc",
		CopperCost: 45, LeadCost: 30, SiliconCost: 10, MaxHP: 240, Range: 6.0, Damage: 32, FireCooldown: 0.75, ProjectileType: "large-orb", ShieldBreakMult: 2.0,
	},
	"hail": {
		Type: "hail", Name: "天火炮台", SpriteKey: "blocks/turrets/hail",
		CopperCost: 55, LeadCost: 35, SiliconCost: 15, MaxHP: 260, Range: 9.0, Damage: 52, FireCooldown: 1.25, ProjectileType: "large-bomb", SplashRadius: 2.2,
	},
	"regen-projector": {
		Type: "regen-projector", Name: "生生不息愈阵", SpriteKey: "blocks/defense/regen-projector",
		CopperCost: 45, LeadCost: 35, MaxHP: 240, Range: 5.5, IsRegen: true,
	},
	"force-projector": {
		Type: "force-projector", Name: "乾坤护盾阵", SpriteKey: "blocks/defense/force-projector",
		CopperCost: 60, LeadCost: 45, MaxHP: 280, Range: 5.5, IsShield: true,
	},
}

// EnemyCatalog includes Merui (using the repaired merui-weapon-heat.png glow layer) and Flare (air counter target).
var EnemyCatalog = map[string]EnemyDef{
	"dagger": {
		Type: "dagger", SpriteKey: "units/dagger", MaxHP: 110, Armor: 0, Speed: 1.9, Damage: 10, Range: 3.5, FireCooldown: 1.0, ProjectileType: "bullet",
	},
	"crawler": {
		Type: "crawler", SpriteKey: "units/crawler", MaxHP: 80, Armor: 0, Speed: 2.5, Damage: 24, Range: 1.4, FireCooldown: 1.2, ProjectileType: "mine-bullet",
	},
	"merui": {
		Type: "merui", SpriteKey: "units/merui", MaxHP: 170, Armor: 3, Speed: 1.6, Damage: 18, Range: 4.5, FireCooldown: 0.95, ProjectileType: "circle-bullet",
	},
	"flare": {
		Type: "flare", SpriteKey: "units/flare", MaxHP: 105, Armor: 0, Speed: 2.8, Damage: 12, Range: 3.8, FireCooldown: 0.9, ProjectileType: "missile", IsFlying: true,
	},
	"fortress": {
		Type: "fortress", SpriteKey: "units/fortress", MaxHP: 520, Armor: 8, Speed: 1.1, Damage: 36, Range: 5.5, FireCooldown: 1.4, ProjectileType: "missile-large", IsBoss: true,
	},
}

// ProjectileCatalog covers all 8 exact repaired front/back projectile layer pairs from commit 5f300b7.
var ProjectileCatalog = map[string]ProjectileVisual{
	"bullet":        {FrontSpriteKey: "effects/bullet", BackSpriteKey: "effects/bullet-back", Speed: 14.0},
	"circle-bullet": {FrontSpriteKey: "effects/circle-bullet", BackSpriteKey: "effects/circle-bullet-back", Speed: 11.0},
	"large-bomb":    {FrontSpriteKey: "effects/large-bomb", BackSpriteKey: "effects/large-bomb-back", Speed: 8.5},
	"large-orb":     {FrontSpriteKey: "effects/large-orb", BackSpriteKey: "effects/large-orb-back", Speed: 13.0},
	"mine-bullet":   {FrontSpriteKey: "effects/mine-bullet", BackSpriteKey: "effects/mine-bullet-back", Speed: 9.0},
	"missile":       {FrontSpriteKey: "effects/missile", BackSpriteKey: "effects/missile-back", Speed: 10.5},
	"missile-large": {FrontSpriteKey: "effects/missile-large", BackSpriteKey: "effects/missile-large-back", Speed: 9.5},
	"shell":         {FrontSpriteKey: "effects/shell", BackSpriteKey: "effects/shell-back", Speed: 12.0},
}

// BlueprintCatalog provides one-click co-op array formations.
var BlueprintCatalog = map[string][]BlueprintPlacement{
	"twin_duo_bunker": {
		{DX: 0, DY: 0, BlockType: "duo"},
		{DX: 1, DY: 0, BlockType: "duo"},
		{DX: 0, DY: 1, BlockType: "copper-wall"},
		{DX: 1, DY: 1, BlockType: "copper-wall"},
	},
	"drill_supply_line": {
		{DX: 0, DY: 0, BlockType: "mechanical-drill"},
		{DX: 1, DY: 0, BlockType: "conveyor", Rotation: 0},
		{DX: 2, DY: 0, BlockType: "conveyor", Rotation: 0},
	},
	"regen_bastion": {
		{DX: 0, DY: 0, BlockType: "regen-projector"},
		{DX: 1, DY: 0, BlockType: "power-node"},
		{DX: 0, DY: 1, BlockType: "copper-wall"},
	},
}

var EncounterPool = []protocol.EncounterOption{
	{ID: "spirit_vein_surge", Title: "灵脉涌泉", Description: "全队钻阵采矿效率 +35%，并立即获得 60 灵铜与 40 仙铅", IconKey: "design-kit/icon-drill"},
	{ID: "array_overclock", Title: "周天星斗阵", Description: "全队仙阵炮塔射速 +25%（局内策略增益）", IconKey: "design-kit/icon-turret"},
	{ID: "aegis_blessing", Title: "太极清心诀", Description: "仙核与全体防线立即修复 300 点耐久，愈阵范围强化", IconKey: "design-kit/round_badge_taiji"},
	{ID: "artisan_discount", Title: "鲁班巧工符", Description: "后续建造灵铜与仙铅消耗降低 20%", IconKey: "design-kit/icon-blueprint"},
}
