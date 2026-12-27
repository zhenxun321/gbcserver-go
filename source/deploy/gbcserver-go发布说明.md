# Gbcserver-Go v1.2.0

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [架构] **模块化单体演进（第一阶段）**：保留单二进制、纯 Go 零 CGO 与 SQLite 单体部署形态，新增独立业务模块 `internal/modules/shop` 与 `internal/modules/status`；HTTP 接口路径、插件协议与 SQLite Schema 完全向后兼容，无破坏性变更。
  - **Shop / Coupon 模块统一**：将商品目录缓存、库存原子扣减、购买事务、兑换码生成/管理与核销幂等逻辑抽离至 `internal/modules/shop.Service`，网页管理端与 Minecraft 插件服务共享同一套核销、跨服隔离与 `requestId` 幂等核心，消除重复实现并移除 `httpapi.Server` 中的商城全局状态字段。
  - **Status 监控模块独立**：将服务器状态探测目标缓存、全量响应 JSON 缓存、并发请求合并（singleflight）、历史采样压缩查询与后台轮询告警 Worker 生命周期完整抽离至 `internal/modules/status.Service`，移除 `httpapi.Server` 中全部 11 个状态监控字段，支持独立启停与配置热更新测试。
- [工程] **自动化 CI 质量门禁与业务不变量测试安全网**：新增 `.github/workflows/ci.yml`（覆盖 `gofmt`、`go vet`、全量 `go test`、核心模块 `-race` 竞态测试、零 CGO 编译、前端 JS 语法与 I18N 全覆盖门禁，以及按路径触发的插件/模组构建）；补齐商城并发库存原子性、兑换码 `requestId` 幂等/跨服隔离、签到积分与排行榜一致性、管理员/玩家会话隔离、历史 Schema 顺序迁移与备份 ZIP 导出/恢复完整性等自动化回归测试。
- [规范] **长期维护架构边界入库**：更新 `CONTRIBUTING.md`，明确禁止向全局 `httpapi.Server` 堆叠跨业务状态、数据表所有权、缓存归属与 Worker 生命周期规范。

## Changelog

- [Architecture] **Modular Monolith Evolution (Phase 0 & Phase 1)**: Preserves single-binary, pure-Go (`CGO_ENABLED=0`), and SQLite deployment with zero breaking changes to HTTP APIs, plugin protocols, or database schemas while introducing dedicated `internal/modules/shop` and `internal/modules/status` domain modules:
  - **Unified Shop & Coupon Module**: Extracted item catalog caching, atomic stock/point purchase transactions, coupon management, and `requestId`-idempotent redemption into `internal/modules/shop.Service`. Both web handlers and the Minecraft plugin service now share a single redemption core with server isolation, removing duplicated logic and shop state fields from `httpapi.Server`.
  - **Independent Status Module & Worker Lifecycle**: Extracted target/response caching, singleflight probe deduplication, sample compaction/history queries, and the background monitor/alert worker lifecycle into `internal/modules/status.Service`, removing all 11 status fields from `httpapi.Server` and enabling isolated worker lifecycle testing.
- [Engineering] **GitHub Actions CI Gate & Business-Invariant Test Safety Net**: Added `.github/workflows/ci.yml` enforcing `gofmt`, `go vet`, full `go test`, `-race` checks on core modules, zero-CGO build verification, frontend JS syntax + I18N checks, and path-filtered plugin/mod builds. Added automated invariant tests covering concurrent stock purchases, coupon `requestId` idempotency and cross-server isolation, check-in/leaderboard consistency, admin/player session isolation, legacy schema upgrades, and backup ZIP export/restore integrity.
- [Docs] **Long-Term Maintenance Rules**: Updated `CONTRIBUTING.md` with modular-monolith boundaries for module isolation, data ownership, cache ownership, and worker lifecycles.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 均包含统一插件/模组 `plugins/gbc-plugin/`（按平台与版本分包的 9 个独立 `GBCPlugin` JAR 与配置说明，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`），并附带服务部署与 API 对接文档（自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`，且不再受支持）。请按服务端平台仅复制对应的 1 个 `GBCPlugin` JAR 到 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录，按包内说明配置 listener 和 `all` 权限令牌。

Windows 程序使用自签名代码签名证书。Windows 默认不信任该证书，可能显示未知发布者或安全警告。签名不代表 Windows 或安全软件已信任程序。

## Install and start

Download and extract `gbcserver-<system>-<architecture>.zip`. The executable inside the ZIP is named `gbcserver.exe` on Windows and `gbcserver` on Linux:

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

Initial administrator setup accepts only local connections. For remote deployment, use SSH port forwarding before opening the administration page. Set the administrator username and password there. Two-factor authentication is optional during setup and can be enabled later in the administration settings. The default HTTP port is 80. If it is unavailable, set a high port before startup with `.\gbcserver.exe httpport 8080` in Windows PowerShell or `./gbcserver httpport 8080` on Linux. If the service is already running, run `.\gbcserver.exe reload` in Windows PowerShell or `./gbcserver reload` on Linux after changing the port. Pass the same `--data-dir <directory>` to startup and configuration commands when using a custom data directory.

Each ZIP includes the unified `GBCPlugin` editions under `plugins/gbc-plugin/` (9 separate JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`), together with deployment, API, and plugin setup guides (starting from `v1.0.9`, legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported). Copy only the matching `GBCPlugin` JAR to your server's `plugins/` (Bukkit family) or `mods/` (Sponge / Fabric / Forge / NeoForge family) directory, then configure the listener and an `all`-scope token using the included documentation.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
