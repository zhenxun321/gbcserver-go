# Gbcserver-Go v1.0.8

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] 统一 Minecraft 插件 `GBCPlugin`（`v1.0.0`，协议版本 `2`）：将原白名单与兑换码功能合并为单个 JAR，支持在 `config.yml` 中按需开关 `whitelist` 与 `coupon` 模块，统一通过主插件端口（默认 `18094`）和单个 `all` scope 令牌通信；同时服务端继续完整兼容旧版双插件（`WhiteListSync` + `CouponPlugin` 与 `18095` 独立端口）。
- [新增] 插件版本识别与非阻断升级提示：新增 `X-GBC-Plugin-*` / `X-GBC-Server-*` 协议头与数据库 schema `0007_plugin_scope_all` 自动迁移；检测到旧版双插件或协议版本不匹配时采用仅告警不阻断策略，通过响应头与限流日志提醒管理员升级。
- [优化] MC 插件多端跨版本兼容：`GBCPlugin` 与保留的 `WhiteListSync` / `CouponPlugin` 均升级为纯 Bukkit/Spigot `1.13.2` API + Java 8 编译（`api-version: '1.13'`、`folia-supported: true`），内置重定位后的 `org.json` 并通过反射适配 Folia 调度器，兼容 Spigot / Paper / Purpur / Leaves / Folia 1.13+ 至 1.21+。
- [修复] Web 管理台与玩家端界面样式级联及圆角一致性修复，管理台“插件接入”与 CLI 新增 `all`（统一插件）令牌签发入口。

## Changelog

- [Feature] Unified Minecraft plugin `GBCPlugin` (`v1.0.0`, protocol `2`): merges allowlist/online-time tracking and `/coupon` redemption into a single JAR with per-module toggles (`modules.whitelist.enabled`, `modules.coupon.enabled`), single primary port (`18094`), and unified `all`-scope Bearer token while preserving full backward compatibility for the legacy dual plugins (`WhiteListSync` + `CouponPlugin` on port `18095`).
- [Feature] Plugin protocol version detection & non-blocking upgrade prompts: added `X-GBC-Plugin-*` / `X-GBC-Server-*` headers and automatic schema migration `0007_plugin_scope_all`; mismatched or legacy plugins trigger rate-limited console/server upgrade warnings without blocking gameplay.
- [Compatibility] Broadened Minecraft server compatibility: `GBCPlugin`, `WhiteListSync`, and `CouponPlugin` now target pure Bukkit/Spigot `1.13.2` API with Java 8 bytecode (`api-version: '1.13'`, `folia-supported: true`), relocated `org.json`, and reflection-based Folia scheduler support across Spigot, Paper, Purpur, Leaves, and Folia (1.13+ to 1.21+).
- [Fix] Resolved Web UI CSS cascade/border-radius inconsistencies and added `all`-scope token issuance to the admin web panel and CLI.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 都包含 `plugins/gbc-plugin/`（推荐统一插件）、`plugins/whitelist/` 和 `plugins/coupon/`（旧版双插件兼容）中的 Minecraft 插件 JAR，并附带服务部署、API 对接和插件配置说明。将所需插件 JAR 复制到 Spigot/Paper/Purpur/Leaves/Folia 服务端的 `plugins/` 目录，按包内说明配置 listener 和令牌。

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
