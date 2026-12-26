# Gbcserver-Go v1.1.8

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [修复] **前端 CSS 间距、截断与控件样式修复**：修复玩家端多服选择器（`目标服务器` 标签折行与 `全部服务器（一键全服授权）` 选项截断）、侧栏激活项左侧青色指示条在圆角处变形、管理端第三方 API 密钥 `授权权限范围（Scopes）` 复选框被全局表单样式撑大以及面板间距/多列行布局与公告按钮尺寸对齐问题。
- [优化] **管理端“插件接入”更名为“插件与 API”并按开关联动显隐**：将侧栏导航与页头标题统一更名为 **插件与 API**（英文 `Plugins & API`）；第三方管理员 API 密钥管理面板默认隐藏，仅在「运行配置 → 安全防护」开启 `adminApiKeyEnabled` 时动态显示，避免关闭状态下的入口指代不明。
- [修复] **状态监控页过期待采样轮询退避修复**：修复 `status-page.js` 中当服务端 `nextSampleAt` 已过期但尚未完成新一轮采样时前端回退等待完整 `samplingIntervalMs`（60 秒）的问题，改为按 `5s` 最小兜底间隔重试，确保状态页与测速/采样更新及时同步。
- [修复] **Windows CRLF 换行符下的内嵌样式单测兼容**：规范化 `TestEmbeddedAdminViewsRemainInsideMainContent` 对内嵌 `shell-layout.css` 的换行符匹配，避免在 Windows 检出 CRLF 时触发误报。
- [优化] **版本号与文档契约全量对齐**：同步更新 `version.go`、`ping.html`、`admin.html`、中英文 i18n 词典、`openapi.yaml`、`source/deploy/部署说明.md`（补齐 9 发行版插件/模组矩阵与新入口名）、`source/deploy/API接口对接.md`（补齐 `/api/admin/update` `apply` 动作与 `1.1.0` 插件版本示例）及 `plugins/gbc-plugin/插件说明.md`。

## Changelog

- [Fix] **Frontend CSS Spacing, Truncation & Control Layout**: Fixed player multi-server selector label wrapping and option truncation, curved cyan left-bar distortion on active sidebar nav items, oversized checkboxes in Admin API Key `Scopes` caused by global input rules, panel spacing/grid row wrapping, and announcement bell button sizing.
- [Improvement] **Renamed "Plugins" to "Plugins & API" with Switch-Gated Panel**: Renamed the Admin Console navigation item and page title to **Plugins & API** (`插件与 API`), and gated the Third-Party Admin API Keys panel behind `adminApiKeyEnabled` (hidden by default until enabled in Runtime Settings).
- [Fix] **Status Page Overdue-Sample Polling Backoff**: Fixed `computeNextPollDelay()` in `status-page.js` so an already-passed `nextSampleAt` retries after the 5s minimum fallback interval instead of waiting a full 60s sampling cycle.
- [Fix] **Windows CRLF Compatibility in Embedded CSS Test**: Normalized `\r\n` line endings in `TestEmbeddedAdminViewsRemainInsideMainContent` so `go test` passes reliably across Windows CRLF and Unix LF checkouts.
- [Improvement] **Version & Documentation Alignment**: Synchronized `version.go`, `ping.html`, `admin.html`, bilingual i18n dictionaries, `openapi.yaml`, `source/deploy/部署说明.md` (updated to the 9-edition plugin/mod matrix and new nav name), `source/deploy/API接口对接.md` (added `/api/admin/update` `apply` action and `1.1.0` plugin version examples), and `plugins/gbc-plugin/插件说明.md`.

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
