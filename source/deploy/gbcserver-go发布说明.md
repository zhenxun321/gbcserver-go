# Gbcserver-Go v1.2.0

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [架构] **模块化单体演进（阶段 0 ~ 阶段 4 全面落地）**：保留单二进制、纯 Go 零 CGO 与 SQLite 单体部署形态，HTTP 接口路径、插件协议与 SQLite Schema 完全向后兼容，无破坏性变更：
  - **Shop / Coupon 模块统一（`internal/modules/shop`）**：将商品目录缓存、库存原子扣减、购买事务、兑换码生成/管理与核销幂等逻辑抽离至 `shop.Service`，网页管理端与 Minecraft 插件服务共享同一套核销、跨服隔离与 `requestId` 幂等核心。
  - **Status 监控模块独立（`internal/modules/status`）**：将探测目标缓存、响应 JSON 缓存、并发合并（singleflight）、历史采样压缩查询与后台轮询告警 Worker 完整下沉至 `status.Service`，支持独立启停与配置热更新。
  - **Checkin 与 Account 模块独立（`internal/modules/checkin`、`internal/modules/account`）**：抽离每日签到、连续奖励曲线与排行榜 20 秒缓存/singleflight，以及玩家网页登录、登出、多服在线状态资料与会话存储。
  - **Admin 与统一 Worker 编排（`internal/modules/admin`、`internal/app`）**：抽离隔离管理员会话、TOTP 绑定单源 TTL 状态与按版本号增量刷新的强类型 `ConfigSnapshot`；新增 `app.Coordinator` 与 `app.RuntimeBridge`，统一编排全部 4 个后台 Worker（状态监控、定期清理、更新检测、自动备份）的顺序启动、失败回滚与逆序优雅停止。
- [契约] **跨端共享协议测试向量（`contracts/`）**：新增 `contracts/protocol_vectors.json` 与 `scripts/check-contracts.cjs`，覆盖签到奖励曲线、同日重复拒绝、Web/Admin 会话隔离、多服兑换码 `requestId` 幂等与跨服隔离，由 Go 侧与 Cloudflare 侧单测共同消费并接入 CI 门禁。
- [修复] **Linux 管理通道超长路径兼容**：在 `cmd/gbcserver` 中兼容 Linux `sockaddr_un.sun_path`（108 字节）内核路径长度限制，数据目录较深时自动回退至临时目录哈希 Socket 路径。
- [工程] **自动化 CI 质量门禁与业务不变量测试安全网**：新增 `.github/workflows/ci.yml`（覆盖 `gofmt`、`go vet`、全量 `go test`、核心模块 `-race` 竞态测试、零 CGO 编译、前端 JS 语法、I18N 与契约门禁，以及按路径触发的插件/模组构建）；更新 `CONTRIBUTING.md` 固化模块化单体边界。

## Changelog

- [Architecture] **Modular Monolith Evolution (Phases 0–4 Complete)**: Preserves single-binary, pure-Go (`CGO_ENABLED=0`), and SQLite deployment with zero breaking changes to HTTP APIs, plugin protocols, or database schemas:
  - **Unified Shop & Coupon Module (`internal/modules/shop`)**: Extracted item catalog caching, atomic stock/point purchase transactions, coupon management, and `requestId`-idempotent redemption into `shop.Service`, shared by both web handlers and the Minecraft plugin service with cross-server isolation.
  - **Independent Status Module (`internal/modules/status`)**: Extracted target/response caching, singleflight probe deduplication, sample compaction/history queries, and the background monitor/alert worker lifecycle into `status.Service`.
  - **Check-in & Account Modules (`internal/modules/checkin`, `internal/modules/account`)**: Extracted daily check-ins, streak reward curves, 20s leaderboard caching/singleflight, and player web login/logout/profile/session management.
  - **Admin & Unified Worker Coordination (`internal/modules/admin`, `internal/app`)**: Extracted isolated admin sessions, single-source TOTP enrollment TTL state, and versioned typed `ConfigSnapshot`; introduced `app.Coordinator` and `app.RuntimeBridge` to manage ordered startup, rollback, and LIFO graceful shutdown across all 4 background workers (status monitor, cleanup, update checker, DB backup scheduler).
- [Contracts] **Cross-Edition Protocol Vectors (`contracts/`)**: Added `contracts/protocol_vectors.json` and `scripts/check-contracts.cjs` covering check-in rewards, repeat rejection, Web/Admin session isolation, and multi-server coupon `requestId` idempotency, consumed by both Go and Cloudflare test suites and enforced in CI.
- [Fix] **Linux Control Socket Path Limit**: Added automatic hashed temporary Unix socket fallback in `cmd/gbcserver` when a deep data directory path would exceed Linux's 108-byte `sockaddr_un.sun_path` limit.
- [Engineering] **GitHub Actions CI Gate & Invariant Test Safety Net**: Added `.github/workflows/ci.yml` enforcing `gofmt`, `go vet`, full `go test`, `-race` checks on core modules, zero-CGO builds, frontend JS syntax, I18N and contract checks, and path-filtered plugin/mod builds; updated `CONTRIBUTING.md` with modular-monolith boundaries.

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
