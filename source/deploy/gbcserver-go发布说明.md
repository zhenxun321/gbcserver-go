# Gbcserver-Go v1.1.9

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [修复] **服务器状态检测与第三方 API 降级链路修复**：修复 `newSafeOutboundDialContext` 解析双栈域名后仅拨号首个 IP（在无 IPv6 路由环境易在 AAAA 记录处超时卡死、导致直连 + 第三方 API 双重 5s 超时并显示 `检测来源: none` / `10005 ms`）的问题，改为在全量 SSRF 私网拦截后按 IPv4 优先顺序多 IP 自动回退；为第三方状态 API 请求补充标准 `User-Agent` 与 `Accept: application/json` 请求头及错误日志；修复 `probeStatusFallback` 提前返回首个 `online=false` 结果导致忽略其他在线响应的问题；状态页前端本地化显示 `TCP 直连` / `全部探测均失败` 并补齐中英文 I18N。
- [新增] **命令行修改管理员安全入口/账号/密码自动解除爆破锁定**：执行 `admin-path`、`admin-username`、`admin-password` 时，自动写入单调递增的数据库解锁时间戳并通过本机管理通道发送 `unlock-admin` 通知运行中的服务，在不中断在线会话与监听端口的前提下立即清除按 IP 与全局管理员登录爆破锁定（兼容 `start` 与独立 `web-serve` 模式）。

## Changelog

- [Fix] **Server Status Probing & Fallback API Resilience**: Fixed `newSafeOutboundDialContext` dialing only the first resolved IP (causing 5s stalls on IPv6-first dual-stack hosts without IPv6 routing, leading to `source: none` and `10005 ms` timeouts) by validating all resolved IPs against SSRF rules and falling back across IPv4-first candidates; added `User-Agent` / `Accept: application/json` headers and error logging for fallback status APIs; updated `probeStatusFallback` to prefer `online: true` responses over early `online: false` results; localized `Direct TCP` and `All probes failed` labels on the status page with full bilingual I18N coverage.
- [Feature] **Instant Admin Brute-Force Lockout Reset on CLI Admin Changes**: Running `admin-path`, `admin-username`, or `admin-password` now records a monotonic database reset marker and dispatches a lightweight `unlock-admin` control action to the running instance, immediately clearing per-IP and global admin login lockouts without dropping active sessions or restarting listeners (works in both `start` and standalone `web-serve` modes).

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
