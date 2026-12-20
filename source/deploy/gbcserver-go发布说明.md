# Gbcserver-Go v1.1.4

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] **L2 多服务器隔离架构**：新增 `0010_multi_server_l2` 数据库迁移与 `ServerStore`，支持统一管理多个 Minecraft 子服节点（`servers`、`server_item_catalogs`、`shop_items.server_id`、`coupons.server_id`），默认零配置向后兼容单服数据。
- [新增] **跨公网统一控制台与受控插件入口**：新增按 `server_id` 维度的 `NodeTracker` 实时节点追踪（握手、心跳超时、MC/插件版本、在线人数、来源 IP 与多 IP 冲突检测）；新增默认关闭、可热生效的公网插件统一入口（`/plugin-api` 可自定义路径），提供强制 HTTPS、节点 CIDR 白名单、按 IP 限流与鉴权失败自动封禁等适度均衡安全防护。
- [新增] **GBCPlugin 双模接入升级**：私网/环回地址及 `localhost` 支持 HTTP/HTTPS，公网 IP 或域名强制 HTTPS 并支持带路径前缀的端点拼接。
- [新增] **管理端 / 玩家端 / 状态页多服全面联动**：管理端新增多服务器节点矩阵、分服令牌签发（支持内网/公网一键生成配置片段）、按服物品目录同步与回退、商品与兑换码分服隔离校验（`UseCoupon` 事务强制校验适用子服）；玩家端支持单服或一键全服授权与多服状态徽章；状态页支持按子服分组展示线路。

## Changelog

- [Feature] **L2 Multi-Server Isolation**: Added migration `0010_multi_server_l2` and `ServerStore` (`servers`, `server_item_catalogs`, `shop_items.server_id`, `coupons.server_id`) with seamless backward compatibility for existing single-server deployments.
- [Feature] **Unified Remote Console & Public HTTPS Plugin Gateway**: Added per-server `NodeTracker` (handshake, heartbeat timeout, MC/plugin version, online player count, source IP, and multi-IP conflict detection) and an opt-in, hot-reloadable public plugin gateway (customizable path prefix, enforced HTTPS, per-node CIDR allowlists, IP rate limiting, and auth-failure auto-ban).
- [Feature] **GBCPlugin Dual-Mode Transport**: Supports HTTP/HTTPS for private/loopback/`localhost` endpoints and enforces HTTPS with path-prefix resolution for remote public endpoints.
- [Feature] **Unified Console, Player & Status UI**: Added an Admin server node matrix, per-server token issuance (LAN/Public config snippet generator), per-server item catalog sync with default fallback, shop/coupon server scoping (enforced in `UseCoupon`), player single-server / one-click all-server authorization with per-server status badges, and per-server status page grouping.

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
