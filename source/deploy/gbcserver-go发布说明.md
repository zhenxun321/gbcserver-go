# Gbcserver-Go v1.2.2

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [架构] **安全策略缓存并入强类型配置快照**：将原 `httpapi.Server` 独立维护的 `securityPolicyCache`（登录限流、密码策略、会话 TTL、防枚举与可信代理 CIDR）合并进 `admin.ConfigSnapshot`，按配置版本号增量刷新，并清理未使用的死代码（`dummyBcryptCompare` 等）。
- [架构] **剩余直写 SQL 收口至领域服务**：将商城旧图路径修复（`shop.Service.RepairLegacyImages`）、管理员 TOTP 防重放计数器消费与过期清理（`admin.Service.ConsumeTOTPCounter`）以及服务器监控端口覆写（`status.Service.UpdatePortOverride`）统一收口到对应领域服务单事务写入并联动缓存失效，补充回归单测。
- [架构] **后台 Worker 独立抽离**：将 `cleanup`、`update-checker` 与 `db-backup` 三个后台任务从 `httpapi.Server` 抽离为 `internal/app` 下的独立 Worker（`CleanupWorker`、`UpdateCheckerWorker`、`BackupSchedulerWorker`），支持独立生命周期与并发单测，同时保持 CLI `Coordinator` 顺序启停与失败回滚不变。
- [契约] **补齐 Java 插件端共享协议契约闭环**：在 `plugins/gbc-plugin/core` 新增轻量 JUnit 测试 `ProtocolContractsTest`，直接读取 `contracts/protocol_vectors.json` 驱动真实 `GBCEngine` 验证全部 7 个统一插件端点、请求头与 `request_id_conflict` 契约，并更新 `.github/workflows/ci.yml` 在修改契约向量时自动触发 Maven 测试。
- [工程] **模组构建与文档同步**：固定 `plugins/gbc-plugin-mods` 构建脚本的 Gradle 版本为 `8.10.2`；同步 `CONTRIBUTING.md`、`contracts/README.md` 与 `README*.md` 中的 Cloudflare 独立仓库指引。

## Changelog

- [Architecture] **Security Policy Merged into Typed Config Snapshot**: Consolidated `securityPolicyCache` (throttling, rate limits, password rules, session TTLs, anti-enumeration, and trusted proxy CIDRs) from `httpapi.Server` into version-tracked `admin.ConfigSnapshot`, and removed unused dead code (`dummyBcryptCompare` and legacy helpers).
- [Architecture] **Remaining Direct SQL Writes Consolidated into Domain Services**: Moved legacy shop image path repair (`shop.Service.RepairLegacyImages`), admin TOTP anti-replay counter consumption (`admin.Service.ConsumeTOTPCounter`), and status monitor port override (`status.Service.UpdatePortOverride`) into single-transaction domain service methods with cache invalidation and unit tests.
- [Architecture] **Standalone Background Workers**: Extracted `cleanup`, `update-checker`, and `db-backup` workers out of `httpapi.Server` into standalone `internal/app` worker types (`CleanupWorker`, `UpdateCheckerWorker`, `BackupSchedulerWorker`) with independent lifecycle unit tests while keeping CLI `Coordinator` orchestration intact.
- [Contracts] **Java Plugin Protocol Contract Loop**: Added lightweight JUnit test `ProtocolContractsTest` in `plugins/gbc-plugin/core` reading `contracts/protocol_vectors.json` to verify all 7 unified plugin endpoints, required headers, and `request_id_conflict` behavior against the real `GBCEngine`, and wired `contracts/protocol_vectors.json` into the Maven CI trigger in `.github/workflows/ci.yml`.
- [Engineering] **Mod Build & Documentation Updates**: Pinned Gradle `8.10.2` in `plugins/gbc-plugin-mods` build scripts and updated `CONTRIBUTING.md`, `contracts/README.md`, and `README*.md` to point to the standalone `gbcserver-cloudflare` repository.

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
