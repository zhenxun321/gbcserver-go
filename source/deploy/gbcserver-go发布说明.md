# Gbcserver-Go v1.0.9

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [修复] 并发与缓存安全性加固：为管理员运行时配置与 TOTP 字段增加 `sync.RWMutex` 读写锁消除数据竞争；禁用 TOTP 时将 `bcrypt` 校验移出锁外；排行榜 `singleflight` 脱离单请求 `Context` 并为排行榜/商城缓存引入版本代次防过期数据回写；新增商品主键改用原子单调递增 ID。
- [修复] 安全与业务边界缺陷：修复自助注册新玩家无法兑换 0 积分免费商品的问题；玩家登录调整为先验证密码再判定封禁/未激活状态以防账号枚举与绕过限流；修复带端口方括号 IPv6 在 `X-Forwarded-For` 中解析失败；一次性兑换码核销校验 `RowsAffected`；插件版本检测移至白名单与鉴权后并限制日志去重表容量；补齐管理员改邮箱格式校验、改密码 6–72 字节校验、兑换码字段空白裁剪、`206 Partial Content` 跳过 gzip 及上传临时文件清理。
- [修复] 状态监控与前端体验：备用状态探测全部失败时立即返回不再空等超时；修复玩家端按 `Esc` 报错导致兑换码弹窗无法关闭、注册验证非 JSON 错误二次读流报错，以及后台删除数据库备份未调用统一确认弹窗的问题。
- [破坏性变更] 插件架构统一：自 `v1.0.9` 起仅提供并支持统一插件 `GBCPlugin`（`plugins/gbc-plugin/`），原旧版双插件（`WhiteListSync`、`CouponPlugin`）不再随发布包提供且不再受支持，请旧版部署迁移至 `GBCPlugin` 并签发 `scope=all` 令牌。
- [修复] Minecraft 插件（`GBCPlugin`）：为 `deliveryLedger` 与 `config.yml` 读写落盘加锁并增加单玩家防重入，保障 Folia 多线程安全；发放超额奖励按物品最大堆叠数自动拆堆，避免背包满时掉落非法超大堆叠。
- [新增] 商城与兑换码统一动态物品 ID 库：后端持久化动态物品库并自动聚合商城商品中文名、兑换码历史物品与自定义 ID；`GBCPlugin` 启动时自动同步运行中游戏服的真实物品列表至 `/items/sync`，管理后台同时支持一键在线同步最新 Minecraft 物品库；商城添加/编辑商品与兑换码生成弹窗共用统一的浮层联想选择器（支持物品 ID 与商城商品名搜索、键盘上下选择、自动规范化与一键记住自定义/模组 ID）。

## Changelog

- [Breaking] Unified plugin only: starting from `v1.0.9`, only the unified `GBCPlugin` (`plugins/gbc-plugin/`) is provided and supported; the legacy dual plugins (`WhiteListSync` and `CouponPlugin`) are no longer bundled or supported. Existing deployments should migrate to `GBCPlugin` with an `all`-scope token.
- [Fix] Concurrency and cache hardening: synchronized runtime admin configuration and TOTP fields with `sync.RWMutex`; moved `bcrypt` verification out of the TOTP disable lock; decoupled leaderboard `singleflight` queries from caller contexts and added generation checks to prevent stale leaderboard/shop cache write-backs; switched new shop item IDs to monotonic atomic IDs.
- [Fix] Security and validation fixes: enabled 0-point free shop item redemption for newly registered users without a `sign_accounts` row; moved password verification before banned/inactive checks in web login to prevent user enumeration and throttle bypass; fixed bracketed IPv6+port parsing in `X-Forwarded-For`; verified `RowsAffected` on one-time coupon redemption; moved plugin version inspection after IP allowlist and authentication with bounded warning keys; added admin email format validation, 6–72 byte password length checks, coupon field trimming, `206 Partial Content` gzip bypass, and multipart temp-file cleanup.
- [Fix] Status fallback and Web UI fixes: return immediately when all fallback status APIs fail; fixed `Escape` key `ReferenceError` blocking coupon modal dismissal and double-read response errors in `player.js`, plus unified confirmation dialog usage when deleting database backups in `admin-config.js`.
- [Fix] Minecraft plugin (`GBCPlugin`): synchronized `deliveryLedger` and `config.yml` access/persistence with per-player re-entrancy guards for Folia thread safety, and split oversized item rewards by `Material#getMaxStackSize()` before delivery/dropping.
- [Feature] Unified dynamic Minecraft item catalog for Shop & Coupons: persisted a dynamic item catalog in SQLite automatically merging synced items, custom/modded IDs, and existing shop/coupon items (with shop display names as search hints); `GBCPlugin` now pushes live server `Material` lists to `/items/sync` on startup, while admins can also trigger one-click online sync from PrismarineJS `minecraft-data`; unified both Shop and Coupon modals onto a shared searchable item-ID combobox with keyboard navigation, ID normalization, and one-click custom ID saving.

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
