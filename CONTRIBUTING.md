# 开发与协作规范（Contributing Guide）

本规范适用于 `Gbcserver-Go` 开源仓库的长期维护与协作。所有提交与版本发布均需遵守以下架构约束、安全红线与文档同步门禁，避免代码与文档产生漂移。

## 1. 仓库结构与单一真源

- **Go 服务端源码**：位于 `source/`（模块 `gbcserver/source`，要求 **Go 1.26+**，保持纯 Go **零 CGO**，确保 23 个跨平台原生构建目标可用）。
- **版本号唯一真源**：`source/internal/version/version.go` 中的 `Current` 常量（不带 `v` 前缀）。
- **内嵌前端唯一真源**：`source/web/` 与 `source/web/embed.go`（直接通过 `go:embed` 嵌入，不维护第二份网页副本）。
  - 新增前端静态资源时，须同步更新 `source/web/embed.go` 的 `go:embed` 清单；若属于受保护的管理端脚本/样式，必须同步加入 `isProtectedAdminAsset`。
  - `source/web/images/logo.png` 为程序内嵌 logo；`source/web/images/readme-login.png` 与 `logo-readme.png` 仅供 README 展示，不嵌入二进制。
- **共享协议契约**：`contracts/protocol_vectors.json` 保存 Go、Cloudflare Workers 与 Java 插件/模组三端共享的协议与业务不变量测试向量，由 `scripts/check-contracts.cjs` 与 `source/internal/httpapi/contracts_vectors_test.go` 自动校验。
- **统一游戏插件/模组**：共享核心与 Bukkit/Sponge 适配器位于 `plugins/gbc-plugin/`（Maven 构建），Fabric/Forge/NeoForge 模组适配器位于 `plugins/gbc-plugin-mods/`（Gradle 构建，直接复用 `plugins/gbc-plugin/core`）。按平台与版本分包发布 **9 个独立 JAR**：Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.13–26.4.1`、Legacy Bukkit/Spigot/Paper `1.8.8–1.12.2`、SpongeAPI 7 `1.12.2`、SpongeAPI 8 `1.16.5`、SpongeAPI 14 `1.21.4`、Fabric `1.20.1`、Fabric `1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`。自 `v1.0.9` 起仅维护并提供统一插件，不再新增或恢复旧版双插件（`WhiteListSync` / `CouponPlugin`）。
- **用户文档与接口契约**：
  - `README.md` / `README.en.md`
  - `openapi.yaml`
  - `contracts/README.md` / `contracts/protocol_vectors.json`
  - `source/deploy/部署说明.md`
  - `source/deploy/API接口对接.md`
  - `source/deploy/gbcserver-go发布说明.md`
  - `plugins/gbc-plugin/插件说明.md`

## 2. 长期架构与安全红线

1. **开源版功能边界**：开源仓库聚焦玩家登录、签到、积分商城、状态监控、管理员配置与插件服务；不引入官网首页或可编辑站点文案配置（`app_config` 中历史文案键仅保留兼容，不对外返回或应用），`updateCheckEnabled` 默认保持 `true`。
2. **认证与网络边界**：
   - 首次管理员初始化仅允许本机 TCP 回环连接；反向代理场景下不得信任外部伪造的 `X-Forwarded-For`。
   - 管理员会话（`X-Admin-Session`）与玩家会话（`X-Web-Session`）严格隔离；管理端静态资源始终优先提供程序内嵌版本并禁用缓存。
   - 管理员 TOTP 时间步通过 SQLite 唯一键原子消费以防重放，不得退化为仅进程内状态；TOTP 二维码必须在本地生成，不得向第三方外发密钥。
   - 除 `GET /healthz`、`GET /api/admin/minecraft-items` 与静态资源外，Web/Admin API 默认采用 POST-only（`allowLegacyGetApi=false`）与请求头 Session（`allowLegacyQuerySession=false`）。
   - 内网插件端口（默认 `127.0.0.1:18094`，旧版独立 `18095` 默认停用）仅允许 loopback/私网/link-local 地址直连，不信任 `X-Forwarded-For`，认证采用每服独立 Bearer Token（推荐 `scope=all`）并绑定 `serverID`。
   - 白名单预登录坚持 fail-closed；兑换码重试必须复用同一个 `requestId` 实现幂等。
3. **前端、I18N 与媒体约束**：
   - 第三方前端依赖须随包本地化并保留许可证文件，避免运行时拉取不可控外链。
   - **I18N 全覆盖红线（强制门禁）**：
     - 凡新增或修改 `source/web/` 下任意 HTML 页面或前端 JS 的用户可见中文文案（含文本节点、`placeholder`/`title`/`aria-label`/`alt`、弹窗/通知/状态模板），必须在同一轮变更中同步补齐 `source/web/i18n-player.js` 或 `source/web/i18n-admin.js` 的英文词条，并执行 `node scripts/check-i18n.cjs` 确保输出 `Total missing i18n strings: 0`。
     - 网页 i18n 仅翻译完整固定文案，不得对动态玩家名、商品名、服务器名执行子串替换；禁止在 `${...}` 动态插值中拼接未翻译的中文短语（应拆分为独立完整模板或先调用 `GBCI18N.t(...)`）。
     - `i18n-admin.js` 中精确词条与具名确认模板（如 `'确认封禁用户'`）必须放在通用兜底模板（`'确认${action}'`）之前，避免截断成中英混杂文案。
   - **头像与图片上传约束**：
     - 单玩家仅允许同时存在 1 个头像文件，统一按 `u_<sha256(username)[:12]>_<ts>_<rand>.<ext>` 命名并在写盘前加锁清理该玩家全部历史头像（含旧命名残留），严禁孤儿头像堆积。
     - 头像上传默认强制压缩与重编码：前端支持选择 PNG/JPG/JPEG/WebP 原图，先经 Canvas 缩放到 `<= 256px`（优先输出 PNG，超限时自动降级为压缩 JPEG），服务端再经 `imageutil.Compress`（`ForceReencode: true`）执行二次压缩校验，禁止直接透传未压缩原图。
   - 涉及账户创建、签到、商城购买、兑换码核销的状态变更必须在单个 SQLite 事务内完成；新增表结构或字段必须通过 `source/internal/store/schema.go` 顺序迁移。
   - 敏感配置（密码哈希、TOTP secret、SMTP 密码、告警 Webhook 地址/密钥/请求头）在读取接口中仅返回 `*Configured` 布尔标志，留空提交保持原值。
4. **分支与多端同步规范**：
   - 本仓库默认主分支为 `main`，所有功能开发、缺陷修复与文档更新必须先在 `main` 完成并通过全量验证。
   - `main` 变更完成后，须同步至独立仓库 `gbcserver-cloudflare`（`main` 分支）并完成 Cloudflare Workers 兼容性适配（包括 SQLite DO / R2 差异、CF 专属管理端 UI 的 I18N 覆盖，以及跨平台备份 ZIP `data.json` 双向导入导出兼容）。
5. **打包与提交禁止项**：
   - 严禁提交运行数据、凭据或密钥（`config.json`、`*.db`、`*.sqlite`、`server.key`、`server.pem`、`*.pfx`、`avatars/`、`source/web/items/`）。
   - 严禁提交本地构建缓存、临时测试目录或仅用于内部运维/交接的文档（已在 `.gitignore` 中排除）。
6. **模块化单体演进与代码边界规则（自 `v1.2.0` 起强制执行）**：
   - **模块划分**：业务域位于 `source/internal/modules/`（`shop`、`status`、`checkin`、`account`、`admin`），启动编排与统一 Worker 生命周期位于 `source/internal/app/`，共享跨端协议测试向量位于 `contracts/`。
   - **禁止扩大全局耦合**：新业务必须归属到明确模块（`source/internal/modules/<domain>`），**禁止**向全局 `httpapi.Server` 继续添加跨业务的缓存、锁、计数器或定时器字段。
   - **单一业务真源与依赖方向**：HTTP Handler 与插件协议 Handler 仅负责协议适配、参数解析与错误映射，不承载跨入口重复的复杂业务规则（例如网页与插件兑换码核销统一复用 `internal/modules/shop.Service`）；禁止模块间循环依赖或直接导入其他模块内部实现。
   - **数据与事务边界**：每张核心业务表应有明确归属模块；跨表或跨模块写操作必须在单个 SQLite 事务中原子完成；多服务器数据在查询与写入两侧均须校验 `serverID`。
   - **缓存与后台任务边界**：缓存归属对应业务模块并明确 Key、TTL 与失效条件（不能作为唯一数据真源）；后台 Worker 统一通过 `internal/app.Coordinator` 编排，接受可取消 `context.Context`、支持幂等启停与优雅退出，并可脱离完整 HTTP Server 独立单测。
   - **共享契约优先**：修改跨端签到奖励、兑换码幂等规则、插件请求头或会话隔离规则时，必须同步更新 `contracts/protocol_vectors.json` 并通过 `node scripts/check-contracts.cjs` 与 Go 契约回归测试。
   - **CI 门禁**：`.github/workflows/ci.yml` 对每次 PR/推送自动执行 `gofmt`、`go vet`、全量 `go test`、核心模块 `-race` 竞态检查、零 CGO 编译、前端语法、I18N、共享协议契约校验及按路径触发的插件/模组构建。

## 3. 本地开发与验证

修改 Go 源码、前端脚本、契约向量或插件后，提交前请完成以下检查：

```sh
# 1. Go 格式化、静态检查、全量单测与核心模块竞态检测
cd source
go fmt ./...
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./internal/app/... ./internal/modules/... ./internal/plugin/... ./internal/store/... ./internal/httpapi/...

# 2. 前端脚本语法检查、I18N 与共享协议契约门禁（需 Node.js）
node --check web/player.js
node --check web/admin-legacy.js
node --check web/admin-config.js
node --check web/admin-tokens.js
node --check web/status-page.js
node --check web/theme.js
node --check web/i18n.js
node --check web/i18n-player.js
node --check web/i18n-admin.js
cd ..
node scripts/check-i18n.cjs
node scripts/check-contracts.cjs

# 3. 统一插件打包验证（需 JDK 21+ 与 Maven 3.9+）
mvn -f plugins/gbc-plugin/pom.xml clean package

# 4. 模组端（Fabric / Forge / NeoForge）打包验证（需 JDK 21+）
# 若本机未安装全局 Gradle，构建脚本会自动局部拉取 Gradle 8.10.2 至 ~/.gbc-toolchains/，
# 仅限命令行局部调用，绝不修改或注册系统/用户环境变量；MC 1.20.1 模块通过 --release 17 输出 Java 17 字节码
pwsh -NoProfile -File plugins/gbc-plugin-mods/build-mods.ps1   # Windows
# sh plugins/gbc-plugin-mods/build-mods.sh                   # Linux / macOS
```

## 4. 文档时效性同步门禁（发版前必查）

为避免文档落后于代码，凡涉及接口增删、配置项变化、插件协议调整、启动命令或版本发布，必须在同一轮变更中核对并同步以下文件：

- [ ] `node scripts/check-i18n.cjs` 通过（`Total missing i18n strings: 0`），中英文切换无漏翻或中英混杂。
- [ ] `node scripts/check-contracts.cjs` 与 `go test -count=1 ./...` 全部通过，共享协议契约零漂移。
- [ ] `main` 变更已同步至独立仓库 `gbcserver-cloudflare`（并通过 `npm run typecheck && npm test`、`node scripts/check-i18n.cjs` 与 `node scripts/check-contracts.cjs`）。
- [ ] `source/internal/version/version.go` 版本号已更新。
- [ ] `openapi.yaml` 的 `info.version`、路径、请求/响应体与源码路由（`source/internal/httpapi/server.go`、`source/internal/plugin/handler.go`）一致。
- [ ] `source/deploy/API接口对接.md` 已同步新增或变更的接口、请求头、错误码与配置字段。
- [ ] `source/deploy/部署说明.md` 已同步目录结构、CLI 命令、运行配置项、监听端口与运维策略，且启动脚本（`source/deploy/linux/*`、`source/deploy/windows/*`）默认数据目录与文档一致（`gbcserver`）。
- [ ] `plugins/gbc-plugin/插件说明.md` 与 `GBCPlugin.java` / `config.yml` / `plugin.yml` 行为一致。
- [ ] `source/deploy/gbcserver-go发布说明.md` 已更新为当前版本的双语更新日志与安装说明。
- [ ] `README.md` 与 `README.en.md` 核心特性摘要与链接准确无死链。

## 5. 多服矩阵（Multi-Server Matrix）覆盖清单与长期防回归规范

`Gbcserver-Go` 采用**统一账号/积分 + L2 多子服业务隔离**模型。凡新增或修改以下任意子系统时，必须核对并保持对应的多服边界与回归测试：

| 业务域 | 隔离模型 | 核心存储 / 键规则 | 强制不变量与防回归要点 |
| --- | --- | --- | --- |
| 节点生命周期（`/api/admin/servers`） | 按 `server_id` 唯一注册 | `servers`、`app_config["serverID"]`、`plugin.NodeTracker` | 至少保留 1 个节点；删除当前默认节点时须在同一事务自动切换 `app_config["serverID"]` 至剩余首个节点，同步清理 `status_alert_state`（`server:<id>`）与内存 `NodeTracker`。 |
| 账号、积分、签到与公告 | 跨服共享 | `users`、`sign_accounts`、`sign_history` | 玩家账号与积分跨服通用；`/api/publicConfig` 暴露所有已启用节点列表与 `defaultServerId`。 |
| 玩家授权、在线状态与分服时长 | 按 `(server_id, user_id)` 隔离 | `plugin_online_sessions`、`plugin_login_attempts`、`user_server_stats` | 玩家端支持单服或 `all` 全服授权/登出；插件 `Join`/`Logout`/`Heartbeat`/租约过期须同步累计 `users.online_time_ms` 与 `user_server_stats.online_time_ms`；`/api/userInfo` 返回 `serverStatuses` 与 `serverOnlineTimes`。 |
| 插件通信与令牌（内网/公网） | 一服一密 + `server_id` 绑定 | `plugin_tokens`、`NodeTracker` | 鉴权校验目标节点已注册且启用、遵守节点级 `allowed_cidrs` 与多 IP 冲突检测；`/api/admin/update` 的 `connectedPlugins` 仅返回在线节点并回填 `serverName`。 |
| 物品目录（`/api/admin/minecraft-items`） | 按 `server_id` 隔离，缺失回退默认 | `server_item_catalogs` | 各子服插件上报 `/items/sync` 写入各自目录互不覆盖；管理端按商品/兑换码所选子服切换前端缓存键。 |
| 商城商品与兑换码 | 可选 `server_id`（空=全服通用） | `shop_items.server_id`、`coupons.server_id`、`plugin_coupon_requests(server_id, request_id)` | 购买限定服商品生成的兑换码自动继承 `server_id`；插件核销事务强制校验 `coupon.server_id == "" || coupon.server_id == principal.server_id`；管理端弹窗异步加载节点列表后须保留待回填 `serverId`。 |
| 状态监控、测速与端口更新 | 按 `server_id` 聚合与区分同名线路 | `status_samples`（稳定 Key `line:[serverId:]<host>:<name>`）、`ports`（`[serverId::]<name>`） | 配置校验允许不同 `serverId` 存在同名线路、禁止同服重名并校验 `serverId` 格式；端口变更保留 7 天历史；`/api/serverStatus` 返回 `serverId`/`serverName`/`appVersion`，状态页与玩家面板均展示归属子服；`/webhook/update-port` 支持可选 `serverId`。 |
| 状态与插件告警 Webhook | 按 `server:<id>` 或 `__global__` 独立追踪 | `status_alert_state.target_key` | 多服线路按子服独立触发宕机/恢复告警，单服失败不污染其他子服；状态与插件告警均支持 `{{serverId}}` 模板变量、指数退避重试、总失败回滚与可选 HMAC-SHA256（`X-GBC-Timestamp` + `X-GBC-Signature-256`）。 |
| 跨平台便携备份（ZIP `data.json`） | 全量多服表导出/导入 | `store.portableBackupTables` | 必须包含 `servers`、`server_item_catalogs`、`user_server_stats`、`shop_items`、`coupons`、`plugin_tokens`、`ports`、`status_samples`、`status_alert_state` 等全部多服表及 `server_id` 字段。 |

- **自动化回归门禁**：涉及多服矩阵或新增业务模块时，必须运行并保持以下测试套件全绿：
  - `go test -count=1 ./internal/httpapi -run "TestMultiServerMatrix|TestAdminServers|TestPerServer|TestShopAndCouponServerIsolation|TestMultiServerAlert|TestStableTargetKey|TestUpdateStatusFiltersOfflineNodes"`
  - `go test -count=1 ./internal/store/... ./internal/plugin/... ./internal/modules/...`
  - `node scripts/check-i18n.cjs` 与 `node scripts/check-contracts.cjs`
