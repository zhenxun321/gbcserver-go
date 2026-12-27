# Gbcserver-Go v1.2.1

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [修复] **多服务器默认节点切换原子化**：创建或更新节点并设为默认时，在同一 SQLite 事务中写入节点与默认 `serverID`。任一步失败都会回滚，接口返回错误。
- [修复] **管理员安全策略与节点管理**：管理员凭据变更和 TOTP 操作遵循自定义锁定策略；CLI 解锁后立即清除旧锁定。节点部分更新保留未提交字段，前端 `setDefault` 请求生效。
- [工程] **配置与生命周期可靠性**：管理配置批量写入改为事务提交；Worker 启停串行化，状态监控启动错误向上传递，CLI 会报告后台任务启动或关闭失败。
- [架构] **强类型配置快照接入运行逻辑**：商城、状态监控、自动备份和更新检测读取版本化配置快照，配置写入后按版本刷新。
- [架构] **账户写操作归属明确**：已验证注册、找回密码账户查询和密码更新持久化移入 `account.Service`，HTTP 层保留邮件验证码与响应适配。
- [架构] **管理员账户维护移入账户服务**：激活、封禁、解封、删除和邮箱更新由 `account.Service` 执行；邮箱唯一性检查与更新在同一事务内完成，HTTP 层继续处理头像与会话清理。
- [架构] **账户创建与改密事务归属**：管理员创建账户及积分账户在账户服务中原子提交；玩家改密的旧密码校验、状态检查和新密码写入也由账户服务处理。
- [架构] **Worker 装配移至 CLI**：`cmd/gbcserver` 负责创建 `app.Coordinator` 并管理 Web 后台任务，`httpapi.Server` 不再持有应用级协调器。
- [修复] **插件发奖账本并发可见性**：确保异步奖励线程读取到最新账本实例，避免并发发奖状态过期。
- [兼容] **插件节点状态展示**：管理端兼容新旧节点状态字段，正确读取在线状态、版本、连接地址和令牌数量。
- [架构] **模块化单体演进（阶段 0 ~ 阶段 4 全面落地）**：保留单二进制、纯 Go 零 CGO 与 SQLite 单体部署形态，HTTP 接口路径、插件协议与 SQLite Schema 完全向后兼容，无破坏性变更：
  - **Shop / Coupon 模块统一（`internal/modules/shop`）**：将商品目录缓存、库存原子扣减、购买事务、兑换码生成/管理与核销幂等逻辑抽离至 `shop.Service`，网页管理端与 Minecraft 插件服务共享同一套核销、跨服隔离与 `requestId` 幂等核心。
  - **Status 监控模块独立（`internal/modules/status`）**：将探测目标缓存、响应 JSON 缓存、并发合并（singleflight）、历史采样压缩查询与后台轮询告警 Worker 完整下沉至 `status.Service`，支持独立启停与配置热更新。
  - **Checkin 与 Account 模块独立（`internal/modules/checkin`、`internal/modules/account`）**：抽离每日签到、连续奖励曲线与排行榜 20 秒缓存/singleflight，以及玩家网页登录、登出、多服在线状态资料与会话存储。
  - **Admin 与统一 Worker 编排（`internal/modules/admin`、`internal/app`）**：抽离隔离管理员会话、TOTP 绑定单源 TTL 状态与按版本号增量刷新的强类型 `ConfigSnapshot`；新增 `app.Coordinator` 与 `app.RuntimeBridge`，统一编排全部 4 个后台 Worker（状态监控、定期清理、更新检测、自动备份）的顺序启动、失败回滚与逆序优雅停止。
- [契约] **跨端共享协议测试向量（`contracts/`）**：新增 `contracts/protocol_vectors.json` 与 `scripts/check-contracts.cjs`，覆盖签到奖励曲线、同日重复拒绝、Web/Admin 会话隔离、多服兑换码 `requestId` 幂等与跨服隔离，由 Go 侧与 Cloudflare 侧单测共同消费并接入 CI 门禁。
- [修复] **Linux 管理通道超长路径兼容**：在 `cmd/gbcserver` 中兼容 Linux `sockaddr_un.sun_path`（108 字节）内核路径长度限制，数据目录较深时自动回退至临时目录哈希 Socket 路径。
- [工程] **自动化 CI 质量门禁与业务不变量测试安全网**：新增 `.github/workflows/ci.yml`（覆盖 `gofmt`、`go vet`、全量 `go test`、核心模块 `-race` 竞态测试、零 CGO 编译、前端 JS 语法、I18N 与契约门禁，以及按路径触发的插件/模组构建）；更新 `CONTRIBUTING.md` 固化模块化单体边界。

## Changelog

- [Fix] **Atomic Multi-Server Default Selection**: Creating or updating a node as the default now writes the node and default `serverID` in one SQLite transaction. Any failure rolls back and returns an error.
- [Fix] **Admin Security Policy and Node Management**: Credential changes and TOTP actions honor custom lockout policies, and CLI unlock clears prior lockouts immediately. Partial node updates preserve omitted fields, and the frontend `setDefault` request works as expected.
- [Engineering] **Reliable Configuration and Worker Lifecycle**: Admin configuration batches commit transactionally. Worker start/stop operations are serialized, status monitor startup errors propagate, and the CLI reports background task startup or shutdown failures.
- [Architecture] **Typed Configuration Snapshot in Runtime Paths**: Shop, status monitoring, automatic backups, and update checks read the versioned configuration snapshot, which refreshes after configuration writes.
- [Architecture] **Account Write Ownership**: Verified registration, recovery target lookup, and password reset persistence now belong to `account.Service`; HTTP handlers retain email-code orchestration and response mapping.
- [Architecture] **Administrator Account Maintenance**: Activation, banning, unbanning, deletion, and email changes now run through `account.Service`. Email uniqueness checks and updates share one transaction, while HTTP handlers retain avatar and session cleanup.
- [Architecture] **Account Creation and Password Changes**: Administrator-created users and points accounts commit atomically in the account service. Player password changes also use the account service for current-password checks, account-state checks, and persistence.
- [Architecture] **Worker Assembly in the CLI**: `cmd/gbcserver` creates the `app.Coordinator` and manages Web background tasks. `httpapi.Server` no longer owns the application-level coordinator.
- [Fix] **Plugin Delivery Ledger Visibility**: Ensure asynchronous reward threads observe the latest ledger instance and avoid stale concurrent delivery state.
- [Compatibility] **Plugin Node Status Display**: The admin UI reads old and new node status fields for online state, versions, connection addresses, and token counts.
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
