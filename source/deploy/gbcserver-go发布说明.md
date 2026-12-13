# Gbcserver-Go v1.0.7

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [优化] SQLite 读写连接池分离与底层参数调优：主库写连接保持单连接串行化防 `SQLITE_BUSY`，新增独立只读连接池（`query_only=1`、按核数并发读），结合 `temp_store=MEMORY`、页缓存与 64 位 `mmap_size` 调优；Web 高频读接口与插件鉴权全面分流至只读池，并支持后台每 30 分钟自动执行非阻塞 `PASSIVE` WAL Checkpoint 与 `PRAGMA optimize`。
- [优化] 内存配置快照与高频响应缓存：`app_config` 引入原子快照缓存与信任代理 CIDR 版本缓存，消除每请求重复查库；`/api/serverStatus`、`/api/leaderboard` 与商城商品列表接入预序列化 JSON 短缓存及单飞合并（singleflight），并在数据变更时自动失效。
- [优化] 数据库索引、插件批量心跳与管理端分页：新增 schema v6 性能索引覆盖排行榜与在线会话清理；插件 `Heartbeat` 批量分块提交（200 条/批），插件令牌校验增加 30 秒 TTL 内存缓存与跨实例即时撤销机制；管理端优惠券查询消除 N+1 子查询，用户与优惠券列表支持可选 `limit`/`offset` 分页。
- [优化] 传输层、并发锁与前端节流：新增池化 Gzip 压缩中间件与分级静态资源 `Cache-Control`；HTTPS Listener 启用 HTTP/2（ALPN `h2`）多路复用；会话存储升级 `sync.RWMutex`，限流桶与登录失败表加入容量上限防内存膨胀；状态探测改为直连 TCP 优先、失败再走备用 API；访问日志默认跳过 2xx/3xx 静态资源降噪；状态页前端接入 `Page Visibility` 后台标签页轮询节流。

## Changelog

- [Performance] SQLite read/write pool separation & tuning: keep the primary write connection serialized to prevent `SQLITE_BUSY`, add a dedicated concurrent read-only pool (`query_only=1`) with `temp_store=MEMORY`, page cache, and 64-bit `mmap_size` tuning; route hot HTTP/plugin read paths to the read pool and run periodic non-blocking `PASSIVE` WAL checkpoint + `PRAGMA optimize` every 30 minutes in background cleanup.
- [Performance] In-memory config snapshot & hot-endpoint caching: added an atomic snapshot cache for `app_config` and versioned trusted-proxy CIDR cache to eliminate per-request config DB queries; added pre-encoded JSON caches with singleflight coalescing and write-through invalidation for `/api/serverStatus`, `/api/leaderboard`, and shop item listings.
- [Performance] Schema v6 indexes, batched plugin heartbeats & admin pagination: added composite indexes for leaderboard sorting and online-session cleanup; batched plugin `Heartbeat` writes in chunks of 200 and cached plugin token auth (30s TTL with instant cross-instance revocation); eliminated N+1 queries in admin coupon listing and added optional `limit`/`offset` pagination for admin user/coupon endpoints.
- [Performance] Transport, concurrency & frontend throttling: added pooled Gzip compression middleware and tiered static `Cache-Control` headers; enabled HTTP/2 (`h2` ALPN) on HTTPS listeners; upgraded session storage to `sync.RWMutex` and bounded rate-limit/failure maps against memory growth; prioritized direct TCP ping before fallback status APIs; reduced stdout contention by suppressing quiet 2xx/3xx static asset access logs by default; added Page Visibility polling throttling on the status page.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 都包含 `plugins/whitelist/` 和 `plugins/coupon/` 中的 Minecraft 插件 JAR，并附带服务部署、API 对接和插件配置说明。将所需插件 JAR 复制到 Paper/Leaves 服务端的 `plugins/` 目录，按包内说明配置 listener 和令牌。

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
