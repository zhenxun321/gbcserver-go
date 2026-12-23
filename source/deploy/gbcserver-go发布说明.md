# Gbcserver-Go v1.1.5

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] **完整数据备份导入导出与跨端互通**：支持通过管理后台或 CLI（`gbcserver backup export` / `gbcserver backup import`）导出/导入包含数据库、玩家头像（`avatars/`）与商城图片（`shop_images/`）的完整 ZIP 备份包，同时内嵌跨端通用快照 `data.json`，实现与 Cloudflare Workers 版双向导入导出兼容；导入恢复兼容完整 ZIP、跨端 JSON、旧版纯库 ZIP 及裸 `.db`，恢复前自动备份当前数据并自动重载服务。
- [新增] **自动检测与一键手动更新**：支持在管理后台或 CLI（`gbcserver update`）自动匹配当前平台 Release 压缩包，严格校验 `SHA256SUMS.txt` 后原地替换可执行文件并自动重启（启动时自动清理 `.old` 残留）。
- [新增] **GBCPlugin `/gbc reload` 热重载指令**：新增管理员指令 `/gbc reload`（权限 `gbc.admin`，默认 OP），支持不重启游戏服重载配置与后台任务，配置校验失败时保留旧配置不中断服务。
- [修复] **插件与服务端稳定性修复**：修复 `GBCPlugin` `connectTimeout` 下限被错误截断、插件卸载时未取消 Folia/Bukkit 心跳任务句柄及未重置升级提示冷却、升级响应头判断过宽等问题；修复 Go 服务端 `stop`/`reload` 参数校验、控制通道 3 秒超时防阻塞、`upgrade-db` 离线升级自动 WAL checkpoint + `.bak` 备份以及英文 CLI 重载提示翻译。

## Changelog

- [Feature] **Full Data Backup Import/Export & Cross-Edition Portability**: Export and import full backup ZIPs (SQLite DB + `avatars/` + `shop_images/` + portable `data.json` snapshot) via Web Admin UI or CLI (`gbcserver backup export` / `import`), enabling bidirectional data migration with the Cloudflare Workers edition. Imports accept full ZIPs, portable `.json` snapshots, legacy DB-only ZIPs, and raw `.db` files, automatically backing up current data and reloading the service.
- [Feature] **Auto-Detection & One-Click Manual Update**: Added platform-matched manual updates in both Web Admin UI and CLI (`gbcserver update`), downloading the matching Release ZIP, strictly verifying `SHA256SUMS.txt`, atomically replacing the executable, and automatically restarting.
- [Feature] **GBCPlugin `/gbc reload` Command**: Added `/gbc reload` (permission `gbc.admin`, default OP) to reload plugin configuration and background tasks without restarting the Minecraft server while keeping the previous valid configuration on validation errors.
- [Fix] **Plugin & Server Reliability Fixes**: Fixed `GBCPlugin` `connectTimeout` lower-bound clamping, Folia/Bukkit heartbeat task cleanup and cooldown reset on `onDisable()`, and strict `X-GBC-Upgrade-Required` header checking; fixed Go server `stop`/`reload` `--data-dir` validation, 3-second control-channel send timeout, offline `upgrade-db` automatic WAL checkpoint + `.bak` backup, and English reload CLI locale text.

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
