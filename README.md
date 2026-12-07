# 天工仙阵 · 独立多人实时战斗服 (`tiangongxianzhen-server-battle`)

独立新建的《天工仙阵》多人联机实时仙阵工坊塔防权威战斗服（纯 Go 1.24 标准库、零第三方依赖、不依赖 `xuanming-server-mmo` 原回合制战斗服）。

## 核心能力
- **20Hz 权威模拟 + 10Hz 快照广播**：32×24 共享仙阵地图、1–4 人实时协作建造/拆除/一键阵图蓝图（`twin_duo_bunker` / `drill_supply_line` / `regen_bastion`）。
- **完整衔接本轮 19 张修复实战贴图**：`regen-projector` 局部脉动光 (`pulse_alpha`)、`force-projector` 护盾负荷 (`shield_load`)、`merui` 炮口热光 (`weapon_heat`) 与 8 类双层前后弹体 (`bullet`/`missile`/`bolt`/`shell`/`laser-bolt`/`mine-bullet`/`circle-bullet`/`large-bomb`)。
- **克制且耐玩的联机策略扩展**：房间词缀（`rich_veins` / `fast_waves` / `iron_carapace` / `endless_mode`）、波次间联机奇遇（支持重随与跳过换资源）、无尽模式、联机春节快捷表情。
- **良心 0 数值硬约束**：鉴权票据与建房入口强制拒绝任何 `combat_bonus != 0` 的请求；支持全队共享春节房间视觉氛围（0 数值加成）。
- **全端传输兼容**：统一 WSS/WS + HTTP CORS 预检放行，全量 JSON 扁平数组格式兼容 Unity `JsonUtility`、WebGL 与微信/抖音/海外小游戏。

## 构建与测试
```powershell
go test -v ./...
go build -o bin/tg-battle-server.exe ./cmd/battle-server
```
