# Gbcserver-Go v1.2.5

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [玩家端公告升级] **多条自定义公告与可控显示范围**：公告系统由单条升级为支持最多 20 条自定义公告，支持逐条启用/停用、置顶优先排序、上下调序、公告级别（普通通知/更新喜讯/重要提醒/紧急公告）与定时生效窗口；默认仅在玩家登录后显示（`logged_in`），管理员可按单条公告自定义为全部页面显示（`all`，如紧急维护公告在未登录登录页同步展示），并支持逐条独立的已读状态追踪及旧版单条公告配置的自动兼容迁移。
- [管理控制台重构] **大型配置模块独立侧边栏分页**：将原先集中在「运行配置」中的高频大模块拆分为独立侧边栏入口——**公告管理**、**邮件服务**、**状态与告警**、**安全中心**、**备份与运维**，原「运行配置」精简聚焦于基础服务参数、积分商城开关、线路端口 Webhook 与内网插件接口；各分页共享统一表单状态，切换不丢未保存修改，并补齐完整中英文 I18N 翻译。
- [在线更新体验与清理修复] **实时下载进度与旧文件自动清理**：在线一键更新与 `gbcserver update` 命令行新增分阶段与实时字节/百分比/下载速度上报，管理端「备份与运维」新增可视化进度条并将轮询超时与后端 5 分钟下载窗口对齐；修复 Windows 自重启时旧进程短时占用导致 `.old` 旧主程序残留的问题（新进程启动后自动后台退避重试删除），并同步清理 `.update-staging` 历史残留与空目录。

## Changelog

- [Player Announcements] **Multiple Custom Announcements & Configurable Display Scope**: Upgraded from a single popup announcement to up to 20 custom announcements with per-item enable/disable, pinning, manual ordering, severity levels (`info` / `success` / `warning` / `danger`), and scheduled start/end visibility windows. Announcements default to logged-in players only (`logged_in`), with per-item admin override to show on all pages including the login screen (`all`, e.g., urgent maintenance), per-item read tracking, and automatic read-only compatibility for legacy single-announcement settings.
- [Admin Console] **Dedicated Sidebar Sections for Major Config Modules**: Split major configuration groups out of the monolithic Runtime Config page into dedicated sidebar entries—**Announcements**, **Mail Service**, **Status & Alerts**, **Security Center**, and **Backup & Ops**—leaving **Runtime Config** focused on core service parameters, Points Shop toggle, Route Port Webhook, and internal plugin settings. Tabs share unified form state so switching never discards unsaved edits, with full bilingual Chinese/English I18N coverage.
- [Self-Updater Progress & Cleanup] **Live Download Progress & Reliable Old-File Cleanup**: Added staged progress reporting (downloaded bytes, total size, percentage, and speed) to both the web self-updater (with a live progress bar and aligned 6-minute polling timeout) and the `gbcserver update` CLI. Fixed Windows `.old` binary leftovers caused by parent-process exit race conditions via background backoff retries on startup, and automatically removes stale/empty `.update-staging` directories.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

游戏服务端统一插件/模组已独立打包为 `GBCPlugin-v1.1.1.zip`（根目录直接包含按平台与版本分包的 9 个独立 `GBCPlugin` JAR 与 `插件说明.md`，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`；自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`）。请按服务端平台单独下载并仅复制对应的 1 个 `GBCPlugin` JAR 到 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录，按说明配置 listener 和 `all` 权限令牌。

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

The unified Minecraft plugin/mod editions are distributed separately in `GBCPlugin-v1.1.1.zip` (containing 9 edition JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`, plus `插件说明.md`; legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported since `v1.0.9`). Download `GBCPlugin-v1.1.1.zip`, copy only the matching `GBCPlugin` JAR to your server's `plugins/` (Bukkit family) or `mods/` (Sponge / Fabric / Forge / NeoForge family) directory, and configure the listener and an `all`-scope token.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
