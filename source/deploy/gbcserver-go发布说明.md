# Gbcserver-Go v1.1.7

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] **三大模组加载器支持（9 发行版 `GBCPlugin` 矩阵）**：新增 Fabric（`1.20.1`、`1.21.1`）、Forge（`1.20.1`）与 NeoForge（`1.21.1`）4 个精简服务端模组发行版，与原有 5 个 Bukkit/Sponge 发行版共同构成 9 个独立 JAR 随发布包一并分发（纯服务端运行，客户端无需安装）。
- [优化] **状态页动态轮询与后端采样缓存联动**：前端状态页移除固定 15s `setInterval`，改为基于 `nextSampleAt` 的 `setTimeout` 动态调度（过期或缺失时回退 `samplingIntervalMs` 并做 5s–60s 上下限兜底）；后端 `statusMonitorInterval` 改为实时读取 `configStore` 并在后台修改后动态重置采样定时器，每次采样完成后主动清空状态响应缓存并将缓存 TTL 限制为不超过当前采样间隔。
- [安全] **收紧第三方管理员 API 密钥超高危边界**：将 `/api/admin/update` 的 `action=apply`（在线自更新）、`/api/admin/backups/import`（数据库覆盖导入恢复）及配置项 `updateCheckAPIBase` 纳入网页管理员会话专属硬隔离清单，第三方 API 密钥调用固定返回 `403`（`status`/`check` 只读更新检查仍支持 `config` 权限范围）。
- [修复] **管理后台 API 密钥前缀展示修复**：在后端 `AdminAPIKeyRecord` 补齐 `keyPrefix` 字段并在前端兼容回退至 `keyId`，修复后台已签发密钥列表中前缀列显示异常的问题。
- [修复] **管理后台登录页密码可见性切换修复**：补齐 `admin-legacy.js` 中 `togglePasswordVisibility` 处理函数及对应双语字典项，修复登录页点击眼睛图标触发 `ReferenceError` 的问题。
- [修复] **API 密钥过期时间本地时区解析**：签发密钥传入 `YYYY-MM-DDTHH:MM`（`datetime-local`）格式过期时间时改为按服务端本地时区（`time.ParseInLocation`）解析，与公告时间窗口保持一致，避免 UTC 偏移导致的提前/延后过期。
- [优化] **监控页版本号与文档契约同步**：更新 `ping.html`、`i18n-player.js`、`openapi.yaml` 及 `source/deploy/API接口对接.md` 至 `v1.1.7`，并清理仓库根目录误残留的 0 字节文件。

## Changelog

- [New] **Fabric, Forge & NeoForge Mod Loader Support (9-Edition `GBCPlugin` Matrix)**: Added 4 streamlined server-side mod editions — Fabric (`1.20.1`, `1.21.1`), Forge (`1.20.1`), and NeoForge (`1.21.1`) — alongside the existing 5 Bukkit/Sponge editions for a total of 9 standalone JARs bundled in every release archive (server-side only; no client installation required).
- [Improvement] **Dynamic Status Page Polling & Real-Time Sampling Cache Sync**: Replaced the fixed 15s `setInterval` in `status-page.js` with dynamic `setTimeout` scheduling driven by `nextSampleAt` (falling back to `samplingIntervalMs` clamped to 5s–60s when missing or expired); updated the backend to read `statusMonitorInterval` live from `configStore`, dynamically reset the monitor timer on config changes, invalidate the cached status response after each completed sampling pass, and cap response cache TTL to the current sampling interval.
- [Security] **Tightened Third-Party Admin API Key Boundaries**: Restricted `/api/admin/update` (`action=apply` self-update), `/api/admin/backups/import` (database restore overwrite), and config key `updateCheckAPIBase` to web admin sessions only (API keys now receive HTTP `403`, while read-only `status`/`check` update queries continue to work with the `config` scope).
- [Fix] **Admin API Key Prefix Display**: Populated `keyPrefix` in `AdminAPIKeyRecord` across issuance, listing, and authentication with a frontend fallback to `keyId`, fixing blank/broken prefix cells in the Admin UI key list.
- [Fix] **Admin Login Password Visibility Toggle**: Implemented `togglePasswordVisibility` in `admin-legacy.js` along with its bilingual i18n entry, fixing the `ReferenceError` when clicking the password eye icon on the admin login page.
- [Fix] **Local Timezone Parsing for API Key Expiration**: Switched `YYYY-MM-DDTHH:MM` (`datetime-local`) parsing to `time.ParseInLocation(..., time.Local)` to match announcement schedules and avoid UTC offset drift.
- [Improvement] **Status Page Version & Doc Alignment**: Updated `ping.html`, `i18n-player.js`, `openapi.yaml`, and `source/deploy/API接口对接.md` for `v1.1.7`, and removed an accidental 0-byte root artifact.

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
