# Gbcserver-Go v1.2.7

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [状态测速与探针引擎升级] **采样历史持久化、真实 SLP RTT 与多记录 SRV 故障切换**：将状态采样主键由 `host:port` 稳定化为基于 `serverId + 线路名` 的采样 Key，端口变更或 Lucky Webhook 改端口时不再清空 7 天历史曲线；Minecraft Java 状态探测升级为标准 SLP `0x01` Ping/Pong 真实 RTT 测速，并支持 RFC 2782 多 SRV 记录按优先级/权重直连故障切换与信号量并发控制；`PersistSample` 写入改为 SQLite 单事务批处理以降低锁竞争；`/api/serverStatus` 与 `ping.html` 新增动态 `appVersion` 与 `serverName` 展示。
- [告警与出站 Webhook 全面增强] **多服维度告警、重试保障、HMAC 签名与 IM 预设**：状态告警与插件离线/恢复告警全面支持多服维度独立追踪（`server:<id>`），模板与负载均携带 `serverId` / `{{serverId}}`；为出站 Webhook 增加指数退避重试、失败状态回滚与最近一次投递状态可视化（管理端展示成功/失败状态、耗时与响应摘要）；新增可选 HMAC-SHA256 签名请求头（`X-GBC-Timestamp`、`X-GBC-Signature-256`）与常用平台预设（`generic` / `dingtalk` / `feishu` / `wecom` / `discord`）；`/webhook/update-port` 支持指定 `serverId` 并在更新端口后异步触发即时重测；`/api/admin/alert/webhook/test` 支持 `plugin_outage` / `plugin_recovery` 事件联调并返回耗时与响应体。
- [多服矩阵全量审计与闭环修复] **分服在线时长、安全删服回退与矩阵回归门禁**：修复 `user_server_stats` 分服在线时长统计并在 `POST /api/userInfo` 中透出 `serverOnlineTimes`；`ServerStore.Delete` 删除默认子服时原子回退 `app_config["serverID"]` 并联动清理 `status_alert_state`、`plugin.NodeTracker` 及状态探测目标缓存；修复 `statusList` 跨服同名线路误判冲突（改为按 `serverId|name` 去重并校验 `serverId` 合法性）；修复管理端异步切服竞态、后台插件升级检测过滤离线节点并补充 `ServerName`、状态页 `.server-group` 分组样式及玩家端状态卡片 `[serverName]` 前缀展示；新增多服矩阵自动化回归测试集并完善 `CONTRIBUTING.md` 与 `API接口对接.md` 文档规范。

## Changelog

- [Status Probe & Latency Engine Upgrade] **Stable Sampling Keys, True SLP RTT & Multi-Record SRV Failover**: Stabilized status sampling keys by `serverId + line name` instead of `host:port`, preserving 7-day uptime/latency history across port changes and `/webhook/update-port` updates. Upgraded Minecraft Java probing to standard SLP `0x01` Ping/Pong RTT measurement with RFC 2782 multi-SRV direct failover and semaphore-bounded concurrency. Wrapped `PersistSample` writes in a single SQLite transaction, and exposed dynamic `appVersion` and `serverName` in `/api/serverStatus` and `ping.html`.
- [Alerting & Outbound Webhook Overhaul] **Multi-Server Scoped Alerts, Delivery Reliability, HMAC Signing & IM Presets**: Scoped status and plugin outage/recovery alerts per server (`server:<id>`) with `serverId` / `{{serverId}}` in payloads and templates. Added exponential-backoff retries, state rollback on delivery failure, and last-delivery status visibility in the admin panel. Added optional HMAC-SHA256 webhook signing (`X-GBC-Timestamp`, `X-GBC-Signature-256`) and built-in IM presets (`generic`, `dingtalk`, `feishu`, `wecom`, `discord`). Extended `/webhook/update-port` with `serverId` targeting and async re-probing, and enhanced `/api/admin/alert/webhook/test` with `plugin_outage`/`plugin_recovery` templates plus `durationMs` and `responseBody` diagnostics.
- [Full Multi-Server Matrix Audit & Regression Suite] **Per-Server Online Time, Safe Node Deletion & Matrix Tests**: Accrued per-server online time in `user_server_stats` and exposed `serverOnlineTimes` in `POST /api/userInfo`. Made `ServerStore.Delete` atomically reassign the default `serverID` when removing the active default node and clean up `status_alert_state`, `plugin.NodeTracker`, and probe target caches. Scoped `statusList` line-name deduplication to `serverId|name` with `serverId` validation. Fixed admin async server-selector races, filtered offline nodes with `ServerName` enrichment in plugin update checks, refined `.server-group` status styles, added `[serverName]` badges on player status cards, and added multi-server matrix regression tests and contributor documentation.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

游戏服务端统一插件/模组已独立打包为 `GBCPlugin-v1.1.2.zip`（根目录直接包含按平台与版本分包的 9 个独立 `GBCPlugin` JAR 与 `插件说明.md`，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`；自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`）。请按服务端平台单独下载并仅复制对应的 1 个 `GBCPlugin` JAR 到 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录，按说明配置 listener 和 `all` 权限令牌。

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

The unified Minecraft plugin/mod editions are distributed separately in `GBCPlugin-v1.1.2.zip` (containing 9 edition JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`, plus `插件说明.md`; legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported since `v1.0.9`). Download `GBCPlugin-v1.1.2.zip`, copy only the matching `GBCPlugin` JAR to your server's `plugins/` (Bukkit family) or `mods/` (Sponge / Fabric / Forge / NeoForge family) directory, and configure the listener and an `all`-scope token.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
