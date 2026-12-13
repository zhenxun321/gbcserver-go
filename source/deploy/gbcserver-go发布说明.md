# Gbcserver-Go v1.0.6

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] 数据库在线自动备份：基于 SQLite `VACUUM INTO` 在线热备并压缩为 ZIP（默认每 24 小时备份一次、保留最近 7 份、存放在数据目录 `backups/` 下，支持自定义目录与策略）；管理端支持立即备份、刷新列表、下载与删除。
- [新增] 后台插件非阻塞启动、双端口独立重试与告警联动：白名单（`whitelistListen`）与兑换（`couponListen`）接口拆分为独立监听协程，插件未就绪或端口暂被占用不再阻塞 Web 服务启动与重载；后台每 15 秒自动重试，持续未就绪满 2 分钟自动复用现有邮件/Webhook 告警渠道发送异常通知并在就绪后发送恢复通知；管理后台同步展示各插件监听的实时就绪、重试与告警状态及顶部告警提示条。
- [新增] 全系列跨平台/跨架构原生构建矩阵扩展至 23 个目标：覆盖 Windows（`386`/`amd64`/`arm64`）、Linux（`386`/`amd64`/`arm64`/`armv5`/`armv6`/`armv7`/`loong64` 龙芯/`ppc64le`/`riscv64`/`s390x`）、macOS（`amd64`/`arm64`）、FreeBSD（`386`/`amd64`/`arm`/`arm64`）、OpenBSD（`amd64`/`arm64`）、NetBSD（`amd64`）与 illumos（`amd64`）。
- [修复] 服务器测速与前端界面显示修复：SRV 记录线路在测速与状态展示中不再拼接易误导的端口号；修复服务器测速卡片未铺满居中、管理端检查更新后“查看 Release”按钮文字未垂直居中以及“备用状态 API”折叠项缺少下拉倒三角提示的问题。
- [修复] 全面加固 Windows 10/11 与 Windows Server 2016–2025 兼容性：托盘消息循环线程绑定、`windows/386` 32 位 `GetMessageW` 判定修复、鼠标悬停误弹菜单修复、`explorer.exe` 重启自动恢复托盘、Server Core/无桌面会话自动降级运行、切换 `NewLazySystemDLL` 防 DLL 劫持、非管理员 `Global\`/`Local\` 单实例锁自动回退以及控制台 UTF-8 编码初始化。
- [更新] 升级纯 Go SQLite 驱动 `modernc.org/sqlite` 至 `v1.64.0`（`modernc.org/libc v1.80.1`），改善跨平台支持与底层性能。

## Changelog

- [Added] Online SQLite database auto-backup using `VACUUM INTO` + ZIP archiving (enabled by default every 24h, keeping 7 recent backups under `<dataDir>/backups`, customizable in Admin settings) with POST management endpoints and Admin UI for immediate backup, listing, download, and deletion.
- [Added] Non-blocking plugin startup with independent dual-port retry and alerting: whitelist (`whitelistListen`) and coupon (`couponListen`) listeners now start and retry independently in the background every 15 seconds without blocking Web startup or reload; sustained failures reaching 2 minutes trigger outage alerts (and recovery notifications once ready) via existing Email/Webhook alert channels, with live listener status cards and a global alert banner in the Admin UI.
- [Added] Expanded native pure-Go release matrix to 23 targets: Windows (`386`/`amd64`/`arm64`), Linux (`386`/`amd64`/`arm64`/`armv5`/`armv6`/`armv7`/`loong64`/`ppc64le`/`riscv64`/`s390x`), macOS (`amd64`/`arm64`), FreeBSD (`386`/`amd64`/`arm`/`arm64`), OpenBSD (`amd64`/`arm64`), NetBSD (`amd64`), and illumos (`amd64`).
- [Fixed] Server ping & Admin/Status UI polish: hid misleading port numbers on SRV-record targets during server ping/status display; fixed ping card full-width alignment, vertical alignment of the "View Release" button after update checks, and the missing dropdown triangle indicator on the fallback Status APIs accordion.
- [Fixed] Hardened Windows 10/11 & Server 2016–2025 compatibility: OS-thread affinity for tray message loop, `windows/386` `GetMessageW` error check, `lParam` mouse event dispatch, `TaskbarCreated` tray recovery, graceful Server Core/headless fallback, `NewLazySystemDLL` loading, `Global\` to `Local\` mutex fallback for non-admin users, and UTF-8 console code page initialization.
- [Updated] Upgraded pure-Go SQLite driver `modernc.org/sqlite` to `v1.64.0` (`modernc.org/libc v1.80.1`).

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 都包含 `plugins/whitelist/` 和 `plugins/coupon/` 中的 Minecraft 插件 JAR，并附带服务部署、API 对接和插件配置说明。将所需插件 JAR 复制到 Paper/Leaves 服务端的 `plugins/` 目录，按包内说明配置 listener 和令牌。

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

Each ZIP includes the WhiteListSync and CouponPlugin JARs under `plugins/whitelist/` and `plugins/coupon/`, together with deployment, API and plugin setup guides. Copy the required JARs to the Paper/Leaves server's `plugins/` directory, then configure listeners and tokens using the included documentation.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
