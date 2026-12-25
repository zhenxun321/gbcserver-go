# Gbcserver-Go v1.1.6

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] **第三方管理员 API 密钥认证体系**：支持在管理后台签发、撤销与审计多把第三方管理员 API 密钥（`Authorization: Bearer` / `X-Admin-API-Key`），底层采用 SHA-256 哈希存储与恒定时间校验，具备全局总开关（默认关闭）、非本机强制 HTTPS、单密钥 CIDR 来源白名单、6 项细粒度权限范围（`users`、`shop`、`coupons`、`servers`、`config`、`backups`）、高危接口与敏感配置项硬禁止以及防暴力破解限流保护。
- [新增] **玩家端弹出式公告与顶栏铃铛入口**：支持在管理后台运行配置中热编辑单条公告（开关、标题、多行正文、4 档严重级别 `info/success/warning/danger` 及可选生效时间窗口），玩家登录页与用户中心顶栏自动显示线性铃铛图标与未读红点；公告内容或生效时间更新时自动弹出一次，关闭后按版本摘要记住已读状态，玩家可随时点击铃铛重看，正文纯 DOM 安全渲染并自动识别 `http(s)://` 链接。
- [优化] **OpenAPI 契约与接口对接文档同步**：补齐 `openapi.yaml` 与 `source/deploy/API接口对接.md` 中 8 处接口契约漂移项，并同步 `/api/publicConfig` 公告字段与第三方管理员 API 密钥文档。
- [修复] **服务管理器配置快照竞态修复**：调整服务启动顺序，在发布管理控制通道前完成 `lastGoodConfig` 快照，避免重载回滚基线在极端竞态下被污染。

## Changelog

- [Feature] **Third-Party Admin API Keys**: Added multi-key issuance, revocation, and auditing in the Admin UI (`Authorization: Bearer` / `X-Admin-API-Key`), backed by SHA-256 hashing and constant-time comparison, with a global master switch (off by default), HTTPS enforcement for non-loopback requests, per-key CIDR allowlists, 6 granular scopes (`users`, `shop`, `coupons`, `servers`, `config`, `backups`), hard blocks on ultra-high-risk endpoints and config keys, and brute-force throttling.
- [Feature] **Player Popup Announcement & Bell Entry**: Added live-editable single-announcement settings in Admin Runtime Config (enable toggle, title, multi-line content, 4 severity levels `info/success/warning/danger`, and optional start/end schedule). Displays an outline bell button with an unread indicator in the player login and dashboard top bars, automatically pops up once whenever the announcement version changes, remembers read state locally, allows reopening via the bell at any time, and safely renders text and `http(s)://` links without `innerHTML`.
- [Improvement] **OpenAPI & API Doc Alignment**: Resolved 8 API specification drifts across `openapi.yaml` and `source/deploy/API接口对接.md`, and documented `/api/publicConfig` announcement payloads and third-party admin API keys.
- [Fix] **Service Manager Config Snapshot Race**: Moved `lastGoodConfig` snapshotting ahead of control-channel publication to prevent rollback baseline poisoning during startup races.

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
