# GBC Server Shared Protocol Contracts

本目录保存 **Go 主版本（`gbcserver-go`）**、**Cloudflare Workers 独立版（`gbcserver-cloudflare`）** 与 **Java 插件/Mod 端（`GBCPlugin` / `GBCServerPlugin`）** 共享的业务不变量与协议测试向量。

## 文件说明

- `protocol_vectors.json`：机器可读的跨端协议契约测试向量，覆盖：
  1. **签到连续奖励曲线与防重复规则**：`10 + min(max(streak, 1), 7) * 5`（第 1~7 天 15→45，第 7 天起封顶 45）、同日防重签、断签重置。
  2. **兑换码核销幂等与跨服隔离**：同 `requestId` 同 payload 幂等重放（200）、同 `requestId` 异 payload 冲突（409 `request_id_conflict`）、跨 `serverID` 禁止核销、一次性券二次核销拒绝。
  3. **插件内网协议路径与请求头**：`/handshake`、`/heartbeat`、`/join/`、`/check/`、`/logout/`、`/api`、`/items/sync`，以及 `X-GBC-Plugin-Version`、`X-Request-ID`、`X-Login-Attempt-ID`。
  4. **管理员与玩家会话隔离**：`X-Admin-Session` 与 `X-Web-Session` 严格隔离，禁止互认。

## 自动化门禁

- **Go 端回归验证**：`source/internal/httpapi/contracts_vectors_test.go` 在 `go test ./...` 中自动读取 `contracts/protocol_vectors.json`，直接驱动 `checkin.Service`、`shop.Service` 与 `httpapi.Server` 逐条校验。
- **Cloudflare 端回归验证**：在 `gbcserver-cloudflare` 仓库由 `cloudflare/test/contracts_vectors.test.ts`（Vitest）直接导入 `contracts/protocol_vectors.json`，校验 Workers / Durable Object 的签到奖励、兑换码幂等与跨服隔离、插件请求头及会话隔离。
- **Java 插件端回归验证**：`plugins/gbc-plugin/core/src/test/java/com/gbc/plugin/core/ProtocolContractsTest.java` 在 `mvn -f plugins/gbc-plugin/pom.xml test`（及 CI `plugin-maven-build`）中自动读取 `contracts/protocol_vectors.json`，通过本地 HTTP 桩驱动真实 `GBCEngine` 校验全部 7 个插件端点路径与 3 个协议请求头零漂移，与 Go、Cloudflare 形成三端契约闭环。
- **跨端 JSON Schema 与规则校验**：`node scripts/check-contracts.cjs` 验证向量文件结构、数值自洽性与关键协议字段完整，已接入 `.github/workflows/ci.yml`。

## 修改原则

任何涉及跨端协议、积分公式、幂等错误码或插件请求头的变更，必须**先更新本目录契约向量**，再同步更新 Go、Cloudflare 与 Java 端实现，确保三端行为零漂移。
