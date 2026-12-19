# Gbcserver-Go v1.1.3

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [清理] 后端无用代码清理：移除 9 个历史演进遗留的未调用内部辅助函数（覆盖 `web_listener.go`、`admin_config.go`、`extras.go`、`security_options.go`、`status_monitor.go`、`verification.go`），精简维护面。
- [清理] 前端遗留代码与 i18n 词典去重：移除 `player.js` 中自管理端拆分残留的死代码与无效 DOM 引用；清理 `i18n-player.js`（22 处）与 `i18n-admin.js`（6 处）重复翻译键，消除静默覆盖隐患。
- [安全] 前端外链加固：`login.html` 外部窗口跳转显式补充 `noopener,noreferrer`。
- [文档] 更新 `README` 玩家登录页预览截图（`source/web/images/readme-login.png`）以匹配最新改版界面。

## Changelog

- [Cleanup] Backend dead-code removal: removed 9 unused legacy helper functions across `web_listener.go`, `admin_config.go`, `extras.go`, `security_options.go`, `status_monitor.go`, and `verification.go`.
- [Cleanup] Frontend residue & i18n deduplication: removed obsolete admin-split code and dead DOM listeners in `player.js`, and deduplicated 22 duplicate keys in `i18n-player.js` plus 6 in `i18n-admin.js` to eliminate silent overrides.
- [Security] Hardened external link opening in `login.html` with explicit `noopener,noreferrer`.
- [Docs] Refreshed the README player login screenshot (`source/web/images/readme-login.png`) to match the updated UI.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 均包含统一插件 `plugins/gbc-plugin/`（`GBCPlugin` JAR 与配置说明），并附带服务部署与 API 对接文档（自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`，且不再受支持）。将 `GBCPlugin` JAR 复制到 Spigot/Paper/Purpur/Leaves/Folia 服务端的 `plugins/` 目录，按包内说明配置 listener 和 `all` 权限令牌。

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

Each ZIP includes the unified `GBCPlugin` JAR under `plugins/gbc-plugin/`, together with deployment, API, and plugin setup guides (starting from `v1.0.9`, legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported). Copy the `GBCPlugin` JAR to your Spigot/Paper/Purpur/Leaves/Folia server's `plugins/` directory, then configure the listener and an `all`-scope token using the included documentation.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
