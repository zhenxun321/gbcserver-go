# Gbcserver-Go v1.1.1

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [变更] 内网插件守护进程握手就绪机制：插件端口绑定后进入「监听中 · 等待 MC 握手」状态，需与 Minecraft 端 `GBCPlugin` 完成 `/handshake` 或 `/heartbeat` 握手保活后才标记为就绪；支持动态心跳超时（`max(90s, 3×heartbeatIntervalSeconds)`）、Latest-Wins 活跃事件槽与精准截止定时器，并在邮件/Webhook 告警中明确区分「端口绑定失败」与「MC 握手超时」。
- [变更] 统一 18094 单端口接入：默认不再启用旧版独立 `18095`（`couponListen`）端口，管理后台令牌签发与配置片段统一指向主插件端口与 `plugin-token`。
- [加固] `/handshake` 协议校验与插件侧优化：严格校验 `Content-Type: application/json`、拒绝尾随垃圾 JSON，并对 `serverVersion` / `pluginVersion` 执行控制字符剥离与长度截断；`GBCPlugin` 修复重复握手日志刷屏并在重连心跳中携带服务端版本与心跳间隔。
- [新增] 运行日志体积上限与自动清理：新增跨平台定额轮转写入器（`gbcserver.log`），支持后台配置单文件上限（`logMaxSizeMB`，默认 10 MB）、保留历史份数（`logMaxBackups`，默认 5 份）与自动清理天数（`logMaxAgeDays`，默认 14 天），保存即热生效，同时在启动、轮转与每小时定时任务中自动清理旧日志。

## Changelog

- [Change] Handshake-based plugin daemon readiness: binding the internal plugin port now enters a "Listening · Waiting for MC Handshake" state and becomes ready only after a verified `/handshake` or `/heartbeat` from `GBCPlugin`; added dynamic heartbeat timeout (`max(90s, 3×heartbeatIntervalSeconds)`), Latest-Wins activity slot, exact deadline timer, and distinct mail/webhook alert messages for port bind failures vs. MC handshake timeouts.
- [Change] Unified 18094 listener: disabled the legacy standalone `18095` (`couponListen`) port by default; admin token issuance and config snippets now point uniformly to the primary plugin port and `plugin-token`.
- [Security] `/handshake` hardening & `GBCPlugin` fixes: enforced `Content-Type: application/json`, rejected trailing JSON payloads, sanitized control characters and length-capped `serverVersion`/`pluginVersion`, fixed repeated handshake log spam in `GBCPlugin`, and included server version & heartbeat interval in heartbeats for reload recovery.
- [Feature] Configurable log rotation & auto-cleanup: added a cross-platform size-capped rotating log writer for `gbcserver.log` with live-applied admin settings for max file size (`logMaxSizeMB`, default 10 MB), max backup count (`logMaxBackups`, default 5), and max retention days (`logMaxAgeDays`, default 14), plus hourly background cleanup.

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
