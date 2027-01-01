# Gbcserver-Go v1.2.6

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [商城物品库同步修复] **插件实时同步缓存失效与自动补同步**：修复 MC 插件推送 `/items/sync` 后服务端内存缓存最长 6 小时未失效的问题（插件上报后立即刷新缓存）；`GBCPlugin v1.1.2` 新增启动失败自动补同步机制，当启动阶段 Go 服务端尚未就绪导致首次物品库同步失败时，会在后续握手或心跳成功时自动重试同步（带并发防重入保护）；管理端新增按 `serverId` 隔离的前端物品库缓存，避免跨子服切换串用，并在当前物品库来自插件同步时点击「同步物品库」前增加二次覆盖确认；同时在线同步拉取 `raw.githubusercontent.com` 列表时复用 GitHub 镜像代理设置。
- [后台 MC 插件版本与升级提示] **全链路版本透传与自动升级检测**：内网插件监听器状态透传已握手节点的 `pluginVersion`，GitHub Release 更新检测同步解析 `GBCPlugin-v<ver>.zip` 资产版本并与服务端配套插件版本对比；管理端「备份与运维 -> 版本与更新检测」新增 MC 插件版本状态与一键下载插件包入口，「运行配置 -> 内网插件接口」卡片展示 `GBCPlugin vX.Y.Z`，多服务器节点列表为过期节点高亮显示可升级版本提示。
- [兑换码管理表格修复] **操作列按钮单行展示**：优化管理端商城兑换码列表列宽与操作列样式，强制 `复制` 与 `删除` 按钮单行不换行、不纵向挤压断字，改善中英文界面下的操作体验。

## Changelog

- [Shop Item Catalog Sync Fix] **Immediate Cache Invalidation & Plugin Auto-Retry**: Fixed the Go server's 6-hour in-memory item catalog cache not invalidating after an MC plugin pushes `/items/sync`. Upgraded `GBCPlugin` to `v1.1.2` so failed startup item catalog syncs automatically retry upon subsequent handshake or heartbeat recovery (with in-flight deduplication). Added per-`serverId` frontend catalog cache isolation, a confirmation prompt before overwriting a live plugin-synced catalog with the online vanilla list, and GitHub mirror proxy rewriting for `raw.githubusercontent.com` item fetches.
- [Admin MC Plugin Version & Upgrade Notice] **End-to-End Version Display & Update Checks**: Propagated `pluginVersion` through internal plugin listener status cards, extended GitHub Release update checks to detect `GBCPlugin-v<ver>.zip` assets alongside the bundled plugin version, added a dedicated MC plugin version & download row in Admin -> Backup & Ops -> Version & Update Check, and surfaced inline upgrade badges on outdated server nodes.
- [Coupons Table UI Fix] **Single-Line Action Buttons**: Adjusted `#coupons-table` column widths and `.coupon-actions` button styles so `Copy` and `Delete` buttons stay neatly side by side without wrapping characters vertically.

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
