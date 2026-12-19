# Gbcserver-Go v1.1.2

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [安全] HTTPS 308 重定向防护：新增可选规范主机配置 `httpsRedirectHost`，严格校验 `Host` 请求头并规范化协议相对路径，防止开放重定向与头注入。
- [安全] 敏感路径与备份目录边界隔离：`staticDir`、`avatarDir`、`tlsCertFile`、`tlsKeyFile` 在 Web 后台改为只读展示（仅限本地 CLI/配置修改）；`dbBackupDir` 强制约束在 `<data-dir>` 内并阻止符号链接逃逸。
- [安全] 管理员凭据变更二次认证与会话吊销：通过后台修改 `adminUsername` / `adminPassword` 须验证 `currentPassword`（已启用 TOTP 时须同时验证 `currentTotpCode`）并受限流保护，成功后自动吊销其他活跃管理员会话；禁止经 `/api/admin/config` 直接修改 `adminTOTPSecret`。
- [安全] 外连 SSRF 防护与协议校验：为状态检测备用 API、Mojang 查询、物品库在线同步及 GitHub 更新检测统一接入私网/本机 IP 拨号拦截并禁用重定向；更新检测发布的 `releaseUrl` 在前后端双重限制为合法 `https://` 链接。
- [安全] 默认策略收紧与响应加固：`portWebhookAuthEnabled` 默认改为 `true`、`allowLegacyQuerySession` 默认改为 `false`；管理员接口不再接受 URL query 中的 `session`；禁用静态与头像目录列举；`writePlain` 改用 `text/plain`；对外错误响应收敛内部异常详情；新增 `Content-Security-Policy` 与可信代理条件下的 HSTS；限制 Minecraft MOTD 嵌套解析深度与长度；白名单管理员 IP 豁免全局登录锁定。
- [安全] CLI 与安装脚本加固：`admin-password` 支持交互式隐藏回显输入与 `--password-stdin`；`install.ps1` / `install.sh` 默认下载并校验 `SHA256SUMS.txt` 完整性清单。
- [优化] 数据库与备份体积瘦身（schema `0009_compact_status_samples`）：`status_samples` 仅保留每条线路最新样本的完整 `status_json`，历史样本自动精简为 `{}`，并移除冗余索引 `idx_status_samples_server_time`，大幅降低日常数据库与热备 ZIP 体积；启动升级旧库时自动完成历史精简。
- [体验] 后台 Webhook 配置新增通用模板与示范：状态告警 Webhook 新增「填入通用模板」按钮一键生成包含全部变量的 JSON 模板；线路端口更新 Webhook 新增请求头与 JSON 请求体示范。

## Changelog

- [Security] HTTPS 308 redirect hardening: added optional canonical `httpsRedirectHost` configuration, strict `Host` header validation, and protocol-relative path normalization to prevent open redirects and header injection.
- [Security] Sensitive path isolation & backup boundary: made `staticDir`, `avatarDir`, `tlsCertFile`, and `tlsKeyFile` read-only in the Web admin panel (local CLI/config only), and scoped `dbBackupDir` strictly inside `<data-dir>` with symlink traversal checks.
- [Security] Admin credential re-authentication & session revocation: changing `adminUsername` or `adminPassword` via the admin API now requires `currentPassword` (plus `currentTotpCode` when TOTP is enabled) with rate limiting, revokes all other active admin sessions on success, and blocks direct `adminTOTPSecret` writes via `/api/admin/config`.
- [Security] Outbound SSRF protection & URL sanitization: added a safe outbound HTTP transport blocking private/loopback IPs and redirects for fallback status APIs, Mojang lookups, online item sync, and update checks; enforced `https://`-only `releaseUrl` validation on both server and client.
- [Security] Secure-by-default & HTTP response hardening: changed defaults to `portWebhookAuthEnabled=true` and `allowLegacyQuerySession=false`, removed URL query session fallback on admin endpoints, disabled directory listing for static/avatar assets, switched `writePlain` to `text/plain`, sanitized internal error details from HTTP responses, added `Content-Security-Policy` and trusted-proxy-aware HSTS, bounded Minecraft MOTD JSON recursion depth/size, and exempted whitelisted admin IPs from global login lockout.
- [Security] CLI & installer integrity: added hidden TTY password prompt and `--password-stdin` to `admin-password`; `install.ps1` and `install.sh` now download and verify `SHA256SUMS.txt` by default.
- [Optimization] Database & backup size compaction (schema `0009_compact_status_samples`): keeps full `status_json` only on the latest sample per route while compacting historical rows to `{}` and dropping redundant index `idx_status_samples_server_time`, significantly reducing database and backup ZIP size (existing databases are compacted automatically on startup).
- [UX] Admin Webhook generic template & example: added a "Fill generic template" button for status alert webhooks (pre-filling JSON payloads with all supported variables) and an inline request example for port update webhooks.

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
