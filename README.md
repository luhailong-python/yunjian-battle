# 云间城记 · 独立实时多人战斗服 (`yunjian-battle`)

本仓库为《云间城记》独立的多人实时战斗服节点（与 `xuanming-server-mmo` 原回合制战斗服**零耦合、零依赖**），作为主控仓 `yunjian-chengji` 的 `battle/` submodule 统一管理。

## 核心特性
- **双实时多人玩法模式**：
  - `coop_wave`：1–4 人实时协同守城（天劫妖潮 5 波联防，自动承接城建服电网/供水覆地加成）
  - `pvp_duel`：城主间实时攻防演武（守方布阵放塔/技能 vs 攻方耗妖力调遣小妖/石傀/牛魔王妖将破阵）
- **纯 Go 1.24 标准库 + 10 Hz Actor 房间模型**：零第三方重依赖，统一 HTTP + RFC 6455 WebSocket（全兼容 PC / Android / iOS / 鸿蒙 / WebGL / 国内外小游戏）。
- **与局外平台服轻量解耦**：共享 HMAC-SHA256 跨服鉴权令牌，战局结束向平台服 `/api/v1/internal/defense-settle` 发起幂等签名结算回调。

## 本地启动与测试
```bash
go test -v ./...
go run . -f etc/defense_node.json
```
