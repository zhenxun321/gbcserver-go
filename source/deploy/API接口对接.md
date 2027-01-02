# GBC Server API 对接说明

本文档描述 Go 服务当前提供的网页接口、兼容 `/api` 分发器以及统一插件 `GBCPlugin` 使用的内网插件接口（自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`，且不再受支持）。Web 默认绑定 `0.0.0.0:80`，证书有效时还会并行绑定 `0.0.0.0:443`；插件 listener 默认绑定 loopback。`0.0.0.0` 只用于服务端监听，客户端应连接服务器实际 IP 或域名。Web 可从所有网卡访问，请用防火墙控制来源，并优先通过 HTTPS 访问。

## 服务地址与通用规则

| 服务 | 默认监听地址 | 用途 |
| --- | --- | --- |
| Web/API HTTP | `0.0.0.0:80` | 网页静态资源、账户、商城、管理接口和健康检查。 |
| Web/API HTTPS | `0.0.0.0:443`（证书有效时） | 与 HTTP 同时启动，使用 data 中的 TLS 证书。 |
| 统一插件 listener（`GBCPlugin`） | `127.0.0.1:18094` | `GBCPlugin` 单端口内网接口：`/handshake` 握手就绪、白名单登录校验、入服确认、在线心跳、登出、`/api` 兑换码与 `/items/sync` 物品库同步（默认已停用旧版独立 `18095` `couponListen` 端口）。 |

实际端口和插件 listener 地址保存在 `gbcserver/gbcserver.db` 的 `app_config` 表中，由顶层设置命令和管理员页面修改。Web listener 默认绑定 `0.0.0.0`（可在管理端改为 `webListenHost`，如反代后改为 `127.0.0.1`），支持 `httpPort=0` 关闭明文 HTTP、`redirectHTTPS` 308 跳转与 HTTPS HTTP/2 多路复用；内网插件 listener 只允许 loopback、RFC1918/IPv6 ULA 或 link-local IP 字面地址，且会检查 TCP 对端是否来自内网（可选配置 `pluginAllowedCIDRs` 进一步限定来源网段），不信任 `X-Forwarded-For`。插件端口绑定后进入「监听中 · 等待 MC 握手」状态，需与 `GBCPlugin` 完成 `/handshake` 或 `/heartbeat` 握手保活后才标记为就绪；支持动态心跳超时 `max(90s, 3×heartbeatIntervalSeconds)`，不经公网反向代理。

> **请求方法说明（默认全面 POST）**：除 `GET /healthz`、`GET /api/admin/minecraft-items`、静态资源与页面外，其余所有 Web/API 与管理端接口默认仅接受 `POST`（`allowLegacyGetApi=false`），同时支持旧版 `GET`/`PUT`/`DELETE` 仅在管理端显式开启 `allowLegacyGetApi=true` 时生效。Session 默认仅通过 `X-Web-Session` / `X-Admin-Session` 请求头传递（`allowLegacyQuerySession=false`）。
>
> **English:** Except for `GET /healthz`, `GET /api/admin/minecraft-items`, and static pages/assets, all Web and Admin API endpoints default to `POST`-only (`allowLegacyGetApi=false`); legacy `GET`/`PUT`/`DELETE` methods require explicitly enabling `allowLegacyGetApi=true`. Sessions are sent via `X-Web-Session` / `X-Admin-Session` headers by default (`allowLegacyQuerySession=false`).

默认 TLS 证书链位于 `<data-dir>/server.pem`，私钥位于 `<data-dir>/server.key`。证书和私钥均有效时，HTTP 与 HTTPS 同时启动；缺少或无法识别证书时只启动 HTTP。替换证书后，可在管理员页面重新加载服务，或在 Windows PowerShell 运行 `.\gbcserver.exe reload`、在 Linux 运行 `./gbcserver reload`；自定义 `--data-dir` 时需传入同一目录。Linux 直接绑定 80/443 需要 root 或 `CAP_NET_BIND_SERVICE`；无该权限时可使用 `httpsport` 设置高位端口。

English: The default TLS certificate chain is `<data-dir>/server.pem`, and the private key is `<data-dir>/server.key`. HTTP and HTTPS start together only when both files are valid; otherwise only HTTP starts. After replacing certificates, reload the service from the administration page, or run `.\gbcserver.exe reload` in Windows PowerShell or `./gbcserver reload` on Linux. Pass the same directory when using a custom `--data-dir`. Binding ports 80 or 443 on Linux requires root or `CAP_NET_BIND_SERVICE`; use `httpsport` to select a high port when that permission is unavailable.

JSON API 返回 UTF-8 JSON。网页用户 session 通过 `POST /api/webLogin` 获取，管理员 session 通过 `POST /api/adminLogin` 获取；两种 session 权限隔离并保存在内存，重启后必须重新登录。不要把 token、session、口令或 TOTP 写入公开日志、URL 或前端静态文件。生产站点可使用内置 HTTPS，也可由 HTTPS 反向代理对外提供服务。

## Web 基础接口

以下 `{base}` 指 Web/API 地址。

English: `{base}` refers to the Web/API base address.

| 方法与路径 | 认证 | 说明 |
| --- | --- | --- |
| `GET /healthz` | 无 | SQLite 可用时返回 `200 {"status":"ok"}`；数据库不可用时返回 `503`。 |
| `POST /api/publicConfig` | 可选 `X-Web-Session` | 返回 `shopEnabled`、`statusMonitorEnabled`、`announcement`（多条自定义弹出式公告：`active/count/version/items[]`，单条含 `id/version/level/displayScope/pinned/title/content/startAt/endAt`；默认 `displayScope=logged_in` 仅登录后返回，自定义 `displayScope=all` 在未登录页也返回）及网页上传大小、商品数量和请求体限制，不包含密钥。（兼容 `GET` 需开启 `allowLegacyGetApi`） |
| `POST /api/webLogin` | 无 | 玩家网页登录。JSON `{ "username":"玩家名", "password":"口令" }`；成功返回 `success/session/username/message`。 |
| `POST /api/webLogout` | Web session | 注销当前玩家 Web 会话。 |
| `POST /api/userInfo` | Web session | 读取当前用户资料、积分、总在线时长、多服在线状态（`serverStatuses`）与分服累计在线时长（`serverOnlineTimes`）。Session 放在 `X-Web-Session`；可附 `username`，但必须和 session 用户相同。 |
| `POST /api/sign` | Web session | 执行每日签到；用 `X-Web-Session` 传 session，可选 `username`。重复签到以 JSON `success:false` 返回。 |
| `POST /api/signHistory` | Web session | 查询签到状态和历史。 |
| `POST /api/leaderboard` | Web 或管理员 session | 查询积分/在线榜单（内置 20 秒预序列化缓存与 singleflight 合并）。Session 放 `X-Web-Session` 或 `X-Admin-Session`。 |
| `POST /api/adminLogin` | 无 | 管理员登录，输入字段见下方示例。 |
| `POST /api/admin/status` | 无 | 查询是否已完成管理员初始化；不会返回自定义管理员安全入口。 |
| `POST /api/admin/setup` | 未初始化且请求来自本机 | 仅接受 loopback TCP 连接；首次设置管理员账户和密码，`totpSecret` 可选。远程管理员请使用 SSH 端口转发。密码服务端生成 bcrypt 哈希后写入数据库。 |
| `POST /api/admin/totp/begin` | 管理员 session | JSON 可选 `secret` 自定义 Base32 密钥，空值时随机生成；换绑已有密钥时还需 `currentCode`。密钥暂存于当前 session，确认验证码前不会写入配置。 |
| `POST /api/admin/totp/confirm` | 管理员 session | 使用新验证码确认启用或换绑；换绑时当前验证码已在 begin 阶段验证。 |
| `POST /api/admin/totp/disable` | 管理员 session | 使用管理员密码和当前验证码关闭双重验证。 |
| `POST /api/admin/config` | 管理员 session | 读取或写入可编辑运行配置（JSON `{"action":"get"}` 或 `{"action":"save","values":{...}}`；兼容 `GET`/`PUT` 需开启 `allowLegacyGetApi`）。读取时同步返回 `pluginListeners` 实时监听/握手/超时/告警状态；密码哈希、TOTP secret、SMTP 密码、Webhook 密钥/地址/请求头仅返回 `*Configured` 布尔状态。写入支持全量开关、安全边界、自动备份、运行日志轮转（`logMaxSizeMB` 1–500、`logMaxBackups` 0–100、`logMaxAgeDays` 1–365，保存即热生效）与告警参数；修改端口、入口、Webhook 路径或 listener 后需重新加载服务。 |
| `POST /api/admin/security/lockouts` | 管理员 session | 查询或解除当前登录失败锁定列表（JSON `{"action":"list"}` 或 `{"action":"unlock","scope":"web|admin|all","key":"..."}`；兼容 `GET` 需开启 `allowLegacyGetApi`）。 |
| `POST /api/admin/mail/preview` | 管理员 session | JSON `{ "scene":"register", "template":{...} }`；`template` 可省略以预览已保存模板。返回主题、HTML 和纯文本。 |
| `POST /api/admin/mail/test` | 管理员 session | JSON `{ "to":"ops@example.com", "scene":"register", "template":{...} }`；`template` 可省略以发送已保存模板。需已启用 `mailEnabled` 并配置 SMTP。 |
| `POST /api/admin/alert/webhook/test` | 管理员 session | JSON `{ "event":"outage|recovery|plugin_outage|plugin_recovery", "url":"...", "method":"POST|PUT", "headers":"...", "secret":"...", "outageBody":"...", "recoveryBody":"..." }`；未传字段回退已保存配置，支持 `{{serverId}}` 变量与可选 HMAC-SHA256 签名（`X-GBC-Timestamp` + `X-GBC-Signature-256`），返回目标 HTTP 状态码、`durationMs` 与 `responseBody` 摘要。 |
| `POST /api/admin/update` | 管理员 session / API Key (`config` 仅限只读) | JSON `{ "action":"status|check|apply" }`；`status`/`check` 查询或触发 GitHub Releases 新版本检测，`apply` 执行在线下载并替换二进制自更新（超高危操作，仅限网页管理员会话，第三方 API 密钥返回 403）。 |
| `POST /api/admin/backups/list` | 管理员 session | 列出当前数据库自动/手动热备 ZIP 文件、目录与最近错误。 |
| `POST /api/admin/backups/create` | 管理员 session | 立即执行 SQLite `VACUUM INTO` 在线热备并打包 ZIP。 |
| `POST /api/admin/backups/download` | 管理员 session | JSON `{ "filename":"..." }`；下载指定备份 ZIP 文件。 |
| `POST /api/admin/backups/delete` | 管理员 session | JSON `{ "filename":"..." }`；永久删除指定备份 ZIP 文件。 |
| `POST /api/admin/backups/export` | 管理员 session | 可选 JSON `{ "dbOnly":false }`；实时导出跨平台便携备份 ZIP（默认含数据库与头像/商品图片，`dbOnly:true` 仅导出数据库），直接返回 `application/zip` 下载流。 |
| `POST /api/admin/backups/import` | 管理员 session | 支持 `multipart/form-data` 上传 `file`（`.zip` 或 `.db`，上限 256MB）或 JSON `{ "filename":"..." }` 指定现有备份；校验通过后先自动备份当前数据，返回 `202 Accepted` 并异步触发重载恢复（需通过管理式 `start` 启动）。 |
| `GET /api/admin/minecraft-items` | 管理员 session | 获取合并后的 Minecraft 物品库（优先插件同步/在线同步/内置物品库，并合并自定义物品与商城提示）。 |
| `POST /api/admin/minecraft-items/sync` | 管理员 session | 传入 `{ "items":[...], "sourceDetail":"..." }` 手动导入，或传空对象在线拉取最新 Minecraft 物品库。 |
| `POST /api/admin/minecraft-items/custom` | 管理员 session | JSON `{ "action":"add|remove", "itemId":"minecraft:diamond" }`；添加或移除自定义物品 ID（最多 2000 项）。 |
| `POST /api/admin/servers` | 管理员 session | 多服节点管理：空 body 或 `{"action":"list"}` 列出节点、实时插件连接状态与公网/内网接入配置；支持 `action` 为 `create`、`update`、`delete`、`config-snippet`（生成对应节点 `GBCPlugin` 配置片段）。创建时传入 `setDefault:true` 或兼容字段 `isDefault:true` 可在同一事务中设为默认节点；事务失败返回 500 且回滚。English: Create with `setDefault:true` (or compatibility alias `isDefault:true`) selects the default node atomically; failures return 500 and roll back.（兼容 `GET` 需开启 `allowLegacyGetApi`） |
| `POST /api/admin/servers/{serverID}` | 管理员 session | 部分更新未提交字段保持原值；传入 `setDefault:true` 或兼容字段 `isDefault:true` 可在同一事务中设为默认节点，事务失败返回 500 且回滚。English: Omitted fields are preserved. Set `setDefault:true` (or `isDefault:true`) to select the node atomically; failures return 500 and roll back. 删除使用 `{"action":"delete"}`。（兼容 `GET`/`PUT`/`DELETE` 需开启 `allowLegacyGetApi`） |
| `POST /api/admin/plugin-tokens` | 管理员 session | JSON `{"action":"list"}` 列出令牌元数据与当前 `serverID`；`{"action":"issue","scope":"...","apiHost":"...","expiresAt":"..."}` 签发令牌并返回 `apiURL` 与一次性 secret。 |
| `POST /api/admin/plugin-tokens/{tokenID}` | 管理员 session / API Key (`servers`) | 撤销指定令牌（兼容 `DELETE` 需开启 `allowLegacyGetApi`）。 |
| `POST /api/admin/api-keys` | 仅网页管理员 session | 第三方管理员 API 密钥管理：`{"action":"list"}` 列出密钥元数据、全局开关与 HTTPS 策略；`{"action":"issue","name":"...","scopes":[...],"allowedCidrs":"...","expiresAt":"..."}` 签发密钥并返回一次性明文；`{"action":"revoke","keyId":"..."}` 撤销密钥。超高危接口，始终禁止使用 API 密钥调用（返回 403）。 |
| `POST /api/admin/api-keys/{keyID}` | 仅网页管理员 session | 撤销指定第三方管理员 API 密钥（兼容 `DELETE` 需开启 `allowLegacyGetApi`；禁止 API 密钥调用）。 |
| `POST /api/admin/control` | 仅网页管理员 session | JSON action 可为 `reload`、`stop`、`install-autostart` 或 `uninstall-autostart`；管理式 `start` 支持网页重载、停止及当前用户自启管理（禁止 API 密钥调用）。 |
| `POST /api/uploadAvatar` | Web session | 支持 `multipart/form-data`（`file` 或 `avatar` 字段，可选 `username`）与 JSON `{ "username":"玩家名", "avatar":"data:image/png|jpeg;base64,..." }`；Session 默认通过 `X-Web-Session` 传入（旧版 body `session` 需开启 `allowLegacyQuerySession`）。接受有效 PNG/JPG/JPEG，服务端强制缩放到最长边 256 像素并重编码，且单玩家仅保留 1 份头像文件。 |
| `POST /api/uploadItemImage` | 管理员 session | 使用 `multipart/form-data` 的 `file` 字段上传商品图片；仅接受 PNG/JPG/JPEG，受配置上限约束并按文件签名校验。图片会缩放到最长边 512 像素并重新编码；旧版 JSON PNG/JPG/JPEG data URL 仍兼容。成功返回本地 `imageUrl`，商品记录不得填写外部图片链接。 |
| `POST /api/serverStatus` | 无 | 返回配置线路状态（直连 TCP + Minecraft SLP `0x01` Ping/Pong RTT 优先，失败再走备用 API，并带预序列化缓存与 singleflight）；每条线路包含 `serverId`、`serverName`、`checkedAt`、`latencyMethod`、七天 `availabilityPercent`、`sampleCount7d` 和最近最多 60 个 `samples`；顶层包含 `appVersion`、`samplingIntervalMs`、`nextSampleAt`。SRV 线路按 RFC 2782 Priority/Weight 顺序多记录直连故障转移，返回 `recordType`、`address`、`resolvedHost`、`resolvedPort`、`resolvedViaSRV`。 |
| `POST /ports` | 无 | 返回端口映射对象。 |
| `POST <webhookPath>/health` | 无 | 线路端口更新 Webhook 健康探测。仅在 `portWebhookEnabled=true` 时可用，关闭时返回 404；`webhookPath` 默认 `/webhook/update-port`。 |
| `POST <webhookPath>` | 默认密钥鉴权 | 仅在 `portWebhookEnabled=true` 时可用（关闭时返回 404）。默认开启 `portWebhookAuthEnabled=true`，需配置 `portWebhookSecret` 并在 `X-Webhook-Secret` 或 `Authorization: Bearer` 中携带。支持可选 `serverId` 字段精准更新多服同名 A/AAAA 线路端口并返回 JSON 状态，状态监控运行时自动触发异步重探；SRV 线路不接受端口更新。 |

English: The administrator setup endpoint accepts requests only over loopback TCP and supports an optional `totpSecret`. Use SSH port forwarding for remote setup. The TOTP begin endpoint accepts an optional custom Base32 `secret`; when omitted or empty, it generates a random secret. Rebinding requires `currentCode`. Pending secrets stay in the current admin session and are persisted only after the confirm code succeeds. Each TOTP time step can be used once. Disabling TOTP requires the administrator password and current code. Administrator login accepts `totp` only when two-factor authentication is enabled.

`statusServers` 的 `recordType` 可设为 `a` 或 `srv`。SRV 主机必须是域名，查询 `_minecraft._tcp.<host>`；可选 `port` 是解析失败时的回退端口，省略时使用 `25565`。SRV 线路不接受端口更新 Webhook。`/api/serverStatus` 的样本历史保留七天。

`mailTemplates` 是按场景名索引的 JSON 对象，支持 `register`、`reset`、`statusOutage` 和 `statusRecovery`。每项可设置 `mode`（`visual` 或 `html`）、`subject`、`brandName`、`accentColor`、`title`、`intro`、`highlightLabel`、`highlightValue`、`footer` 和 `html`。自定义 HTML 单项上限为 64 KiB，整个配置上限为 256 KiB。模板变量会做 HTML 转义，状态通知的 `targetsHtml` 由服务端生成。

English: `statusServers.recordType` accepts `a` or `srv`. An SRV host must be a domain name and resolves `_minecraft._tcp.<host>`. An optional `port` is the fallback when lookup fails; it defaults to `25565`. Port update webhooks do not modify SRV targets. Status samples are retained for seven days.

`mailTemplates` is a JSON object keyed by `register`, `reset`, `statusOutage`, and `statusRecovery`. Each entry supports `mode` (`visual` or `html`), `subject`, `brandName`, `accentColor`, `title`, `intro`, `highlightLabel`, `highlightValue`, `footer`, and `html`. Custom HTML is limited to 64 KiB per scene and the full configuration to 256 KiB. Template values are HTML-escaped; the server generates `targetsHtml` for status notifications.

玩家登录示例：

### 第三方管理员 API 密钥认证（v1.1.6+）

除网页后台 `X-Admin-Session` 外，可在「运行配置 → 安全防护」开启 `adminApiKeyEnabled=true`（默认关闭）后，在「插件与 API → 第三方管理员 API 密钥」签发独立密钥供机器人、脚本或外部服务调用：

- **传递方式（仅请求头）**：`Authorization: Bearer gbc_ak_<keyID>_<secret>` 或 `X-Admin-API-Key: gbc_ak_<keyID>_<secret>`。严禁通过 URL 查询参数（`apiKey` / `api_key` / `adminApiKey`）传递，命中即返回 `400 query_auth_forbidden`。
- **传输与来源防护**：非本机回环调用默认强制 HTTPS（`adminApiKeyRequireHTTPS=true`）；每把密钥支持独立的 `allowedCidrs` 源 IP 白名单、可选过期时间与随时撤销；连续 10 次认证失败（10 分钟窗口）将锁定该源 IP 15 分钟（`429`）。
- **细粒度权限 Scope**：`users`（用户管理与排行榜）、`shop`（商城商品、物品库与商品图片上传）、`coupons`（兑换码管理）、`servers`（多服节点与插件令牌）、`config`（常规运行配置、安全锁定、邮件测试与更新状态/检查）、`backups`（数据库备份列表、创建、下载与导出）。调用旧版 `/api` 管理方法时，携带 API 密钥请求头后无需再传 `session` 字段。
- **超高危操作硬隔离（始终返回 `403`，仅限网页管理员会话）**：`/api/admin/setup`、`/api/admin/totp/*`、`/api/admin/control`、`/api/admin/api-keys*`、`/api/admin/update`（`action=apply` 在线自更新）、`/api/admin/backups/import`（数据库导入覆盖恢复），以及 `/api/admin/config` 中对 `adminUsername`、`adminPassword`、`adminPasswordHash`、`totpSecret`、`adminTOTPSecret`、`adminPath`、`adminApiKeyEnabled`、`adminApiKeyRequireHTTPS`、`updateCheckAPIBase` 的修改。

第三方管理员 API 密钥调用示例：

```sh
curl -sS -X POST 'https://gbc.example.com/api' \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer gbc_ak_<keyID>_<secret>' \
  --data '{"method":"getAllUsers"}'
```

玩家登录示例（旧版兼容）：

```sh
curl -sS -X POST 'https://gbc.example.com/api/webLogin' \
  -H 'Content-Type: application/json' \
  --data '{"username":"Steve","password":"玩家密码"}'
```

返回的 `session` 应由调用方安全保存，然后以 `X-Web-Session` 请求用户资料：

```sh
curl -sS -X POST 'https://gbc.example.com/api/userInfo' \
  -H 'X-Web-Session: <web-session>'
```

管理员登录使用数据库中的管理员账户和 bcrypt 密码哈希；如果已启用双重验证，还需提供 TOTP 验证码。请求字段为 `name`、`passwd`、`totp`：

```json
{"name":"admin","passwd":"管理员密码","totp":"当前六位验证码"}
```

成功返回 `{ "success":true, "session":"...", "message":"管理员登录成功" }`。后续管理请求使用 `X-Admin-Session`；兼容 `/api` 也支持 `session` 参数。失败请求按来源 IP 限流。

商品图片使用管理员 session 直接上传文件，服务端按文件魔数识别格式并返回本地路径；不要把公网 URL 写入商品记录：

```sh
curl -sS -X POST 'https://gbc.example.com/api/uploadItemImage' \
  -H 'X-Admin-Session: <admin-session>' \
  -F 'file=@./product.png'
```

成功响应中的 `imageUrl` 形如 `/items/<随机文件名>.png`，随后把它作为 `addShopItem` 或 `updateShopItem` JSON 的 `image` 字段。省略 `image` 时使用内置默认图；旧客户端提交 PNG/JPG/JPEG data URL 仍可兼容。历史生产目录中的 WebP/GIF 文件可以继续被引用，并可使用 `compress-images` 保留格式处理，但新上传会拒绝这两种格式。

## 兼容式 `/api` 分发器

旧版网页动作仍使用 `POST` 或 `GET /api`，通过 `method` 字段选择操作。例如 `POST /api` 的 JSON body 可为 `{"method":"getShopItems"}`；查询参数和 body 也可混用，body 同名字段优先。旧式业务失败大多仍以 HTTP 200 和 `{success:false,message}` 表示；登录、注册等部分动作返回纯文本。客户端应检查业务字段，不能只判断 HTTP 200。

| method | 权限 | 必需字段或用途 |
| --- | --- | --- |
| `getShopItems` | 无（管理端带 `X-Admin-Session`） | 读取商城商品；兼容 GET/POST。`shopEnabled=false` 时非管理员返回 `{success:false,disabled:true,shopEnabled:false,message:"管理员未启用商城"}`，管理员仍可读取并附带 `shopEnabled` 字段。 |
| `purchaseItem` | 玩家 session | `username`、`itemId`；用户名必须属于当前 Web session。`shopEnabled=false` 时返回 `{success:false,disabled:true,message:"管理员未启用商城"}`。 |
| `changePassword` | 玩家 session | `name`、`oldpasswd`、`newpasswd`；本人修改密码。 |
| `login` / `logout` | 玩家 session | `name`；旧版 Minecraft 网页授权与登出兼容入口。新插件必须改用专用白名单 listener。 |
| `regist` | 无 | `name`、`passwd`、`email`；触发注册验证码邮件。 |
| `verifyRegist` | 无 | `email`、`code`；验证注册邮件验证码。 |
| `repasswd` | 无 | `name`、`newpasswd`；申请密码重置邮件。 |
| `verifyCode` | 无 | `email`、`code`；验证重置验证码。 |
| `getAllUsers` | 管理员 session | 查询用户列表；v1.0.7 起支持可选分页参数 `limit`（1–1000）与 `offset`（>=0），传入 `limit` 时返回 `total`、`limit`、`offset`（不传保持全量返回）。 |
| `createUser` | 管理员 session | `name`、`passwd`、`email`、`session`；管理员直接创建玩家账户。 |
| `activateUser` / `banUser` / `unbanUser` / `deleteUser` | 管理员 session | `name`；启用、封禁、解封或删除用户。 |
| `updateEmail` | 管理员 session | `name`、`newEmail`；更新邮箱。 |
| `addShopItem` | 管理员 session | JSON body 中提供 `name`、`itemId`、`amount`、`points`、`stock`、`image`、`description` 等商品字段；`image` 必须是上传接口返回的本地路径，省略时使用默认图。 |
| `updateShopItem` | 管理员 session | JSON body 中提供商品 `id` 和要更新的字段；图片只能使用上传接口返回的本地路径。 |
| `deleteShopItem` | 管理员 session | `itemId`；删除商品。 |
| `generateCoupon` | 管理员 session | JSON body `{ "type":"item|bundle", "items":[{"itemId":"...","amount":1}], "expiresAt":"RFC3339时间" }`；可选 `designatedPlayer`、`oneTimeUse`。 |
| `getCoupons` / `deleteCoupon` | 管理员 session | 查询兑换码（v1.0.7 起支持可选 `limit`/`offset` 分页与 `total` 字段，内部批量装配无 N+1）；删除时提供 `code`。 |
| `useCoupon` | 不可通过 Web listener 使用 | Web `/api` 返回 401。必须通过下方内网统一插件端口（默认 `18094`）和 `all` scope 令牌调用。 |

管理员 session 兼容参数可以放在 `session` 字段或 `X-Admin-Session` header。`addShopItem`、`updateShopItem` 和 `generateCoupon` 的业务字段必须放在 JSON body。`uuid`、`loginTime`、`onlineTime` 不允许由客户端指定；关键参数不能包含空格。

## GBCPlugin 统一内网插件接口

自 `v1.0.9` 起仅提供并支持统一插件 `GBCPlugin`；自 `v1.1.1` 起默认仅启用主插件端口（`127.0.0.1:18094`，跨机器时配置为服务端私网 IP 如 `http://10.20.0.5:18094`），默认关闭旧版独立 `18095`（`couponListen`）端口。地址只允许 loopback、RFC1918、IPv6 ULA 或 link-local IP 字面地址，协议使用内网 HTTP，不经公网反向代理。

每台游戏服使用 `plugin-token issue --server-id <稳定服务ID> --scope all`（或在管理员网页“插件与 API”页）签发一个独立的 `all` scope Bearer token（`server_id` 必须与数据库配置 `serverID` 一致，默认 `default`）。所有插件接口均为 `POST`，统一携带请求头：

```http
Authorization: Bearer <all-scope-token>
Content-Type: application/json
X-GBC-Plugin-Name: GBCPlugin
X-GBC-Plugin-Version: 1.1.1
X-GBC-Plugin-Protocol: 2
```

### 握手、白名单与在线心跳接口

路径中的用户名需进行 URL path 编码。

| 路径 | 请求 | 成功响应与说明 |
| --- | --- | --- |
| `POST /handshake` | 可选 JSON `{"serverVersion":"1.21.8","pluginVersion":"1.1.0","heartbeatIntervalSeconds":30}`（严格校验 `Content-Type: application/json` 且拒绝尾随垃圾 JSON） | `{"ok":true,"serverId":"default","protocol":2}`。触发插件守护状态由「监听中 · 等待 MC 握手」切换为就绪，并登记心跳超时基准 `max(90s, 3×heartbeatIntervalSeconds)`。 |
| `POST /check/{username}` | 空 body | `{"allowed":true,"reason":"authorized","loginAttemptId":"...","expiresAt":<毫秒时间戳>}`。业务拒绝返回 `403`、`allowed:false` 与稳定 `reason`。 |
| `POST /join/{username}` | Header `X-Login-Attempt-ID: <loginAttemptId>` | `{"ok":true,"alreadyOpen":false}`。仅确认 `/check` 创建的有效登录尝试。 |
| `POST /heartbeat` | JSON `{"players":["Steve","Alex"],"serverVersion":"1.21.8","heartbeatIntervalSeconds":30}`（`serverVersion`、`heartbeatIntervalSeconds` 可选，用于服务端重载后的状态与元数据恢复） | `{"ok":true,"rejectedPlayers":[]}`；最多 5000 名玩家。无有效账户或在线授权记录的在线玩家会列入 `rejectedPlayers`，插件应将其移出服务器。 |
| `POST /logout/{username}` | 空 body | `{"ok":true,"alreadyClosed":false}`。 |
| `POST /items/sync` | JSON `{"serverVersion":"1.21.8","items":["minecraft:diamond",...]}`（1–20000 项，请求体上限 2 MiB） | `{"ok":true,"count":1234}`。同步服务端可用物品库供管理端商城/兑换码使用。 |

鉴权失败返回 401，scope 不匹配、来源不允许或 `server_id` 不匹配返回 403，方法不支持返回 405，Content-Type 非法返回 415，服务/数据库暂不可用返回 503。插件应按 fail-closed 策略处理白名单错误。令牌只放在插件配置和受限的服务端密钥存储中，不能放进网页代码。

English: `POST /handshake` transitions the internal plugin daemon from "Listening · Waiting for MC Handshake" to ready and registers the dynamic heartbeat timeout `max(90s, 3×heartbeatIntervalSeconds)`. `POST /heartbeat` reports online names without a valid account or online authorization in `rejectedPlayers` and accepts optional `serverVersion` / `heartbeatIntervalSeconds` for reload recovery. `POST /items/sync` uploads the game server's item catalog (up to 20,000 items).

### 兑换码接口（`POST /api`）

`GBCPlugin` 通过同一内网插件端口（例如 `http://127.0.0.1:18094/api`）调用兑换接口：

```http
POST /api HTTP/1.1
Authorization: Bearer <all-scope-token>
Content-Type: application/json
X-Request-ID: <稳定且唯一的请求ID>
X-GBC-Plugin-Name: GBCPlugin
X-GBC-Plugin-Version: 1.1.1
X-GBC-Plugin-Protocol: 2
```

```json
{
  "method": "useCoupon",
  "username": "Steve",
  "code": "ABCD-EFGH",
  "requestId": "<与X-Request-ID相同的请求ID>"
}
```

成功响应为 `{"success":true,"message":"兑换成功","items":[{"itemId":"minecraft:diamond","amount":1}]}`；业务拒绝为 `success:false`。网络超时、408、425、429、5xx 等可重试响应时，客户端必须使用**同一个** `requestId` 重试。Go 在 SQLite 中以请求 ID 保存兑换结果，防止重试重复扣码；更换 request ID 会被视作新请求。调用方应核对响应成功后再发放物品。

接口错误包括 400 参数不完整、401 token 缺失或无效、403 来源或权限不符、405 非 POST、415 非 JSON、429 限流、413 body 超限、503 服务不可用。不要把内网插件端口直接暴露公网。

### 可选跨公网受控插件入口（默认 `/plugin-api/*`）

当游戏服与 Web 服务不在同一内网时，可在管理端显式开启 `pluginPublicAccessEnabled=true`（默认关闭），通过 Web 端口挂载受控公网插件入口：

- **路径前缀**：由 `pluginPublicPath` 配置（默认 `/plugin-api`，禁止与 `/api`、`/avatars`、`/healthz`、`/ports` 等系统保留路径冲突），其下完整转发上述 7 个插件路由（`/handshake`、`/heartbeat`、`/check/{username}`、`/join/{username}`、`/logout/{username}`、`/api`、`/items/sync`）。
- **传输与鉴权约束**：默认强制 HTTPS（`pluginPublicRequireHTTPS=true`）；严格禁止通过 URL query 传递 `token` 或 `session`（命中直接返回 `400 {"success":false,"error":"query_auth_forbidden"}`）；仍须在请求头携带每服独立 `Authorization: Bearer <token>`，并支持按节点配置 `allowedCidrs` 限制来源网段。
- **独立防爆破限流**：公网插件入口在全局 IP 黑白名单之后、Web 登录速率桶之前拦截，采用独立的插件鉴权失败锁定策略（默认 10 分钟内失败 15 次锁定 15 分钟，可通过 `pluginAuthMaxFailures`、`pluginAuthFailureWindowSec`、`pluginAuthLockSec` 调整）。

## 令牌与安全检查

```sh
# 交互选择签发或撤销，并输出插件配置片段
./gbcserver plugin-token

# 自动化脚本仍可使用显式参数模式（推荐统一插件使用 --scope all）
./gbcserver plugin-token issue \
  --db /var/lib/gbcserver/gbcserver.db \
  --server-id default --scope all
```

令牌明文只在签发时显示一次。发生泄露时立即撤销旧 `token_id` 并重新签发。白名单和兑换的数据库路径必须与正在运行的服务所用数据库一致。首次部署时先生成配置/数据库并启动一次，再签发 token；已有数据库不应通过删除文件来重置。

## 多服矩阵（Multi-Server Matrix）隔离与联动契约

统一控制台同时管理多个子服节点（`servers` 表）时，各接口按以下契约执行隔离或跨服共享：

- **跨服共享**：玩家账号（`users`）、积分与签到（`sign_accounts` / `sign_history`）、排行榜、公告。
- **按 `serverId` 严格隔离**：
  - **插件鉴权与节点追踪**：每把插件令牌绑定单个 `server_id`，按节点校验 `enabled` 与可选 `allowed_cidrs`，并独立统计在线人数、版本与多 IP 冲突；删除节点时自动清理 `NodeTracker` 内存状态与 `status_alert_state`（`server:<id>`），若删除的是默认节点则在同一事务自动切换 `app_config["serverID"]` 到剩余首个节点。
  - **玩家入服授权与分服在线时长**：`/api` `login`/`logout` 支持指定 `serverId` 或 `all`；插件 `Join`/`Logout`/`Heartbeat`/租约过期同步累加 `users.online_time_ms` 与 `user_server_stats.online_time_ms`；`/api/userInfo` 同时返回 `serverStatuses` 与 `serverOnlineTimes`。
  - **物品目录**：`POST /items/sync` 与 `GET /api/admin/minecraft-items?serverId=<id>` 按子服隔离，未同步时回退默认目录。
  - **商城商品与兑换码**：`serverId` 留空表示全服通用，非空表示限定子服；玩家购买限定服商品时生成的兑换码自动继承 `serverId`；插件 `/api` 核销 `useCoupon` 严格校验 `coupon.server_id` 与令牌 `server_id` 一致。
  - **状态监控、端口更新与告警 Webhook**：不同 `serverId` 允许配置同名线路（同一 `serverId` 内禁止重名）；采样使用稳定 Key 保证端口变更不丢历史；`/webhook/update-port` 支持可选 `serverId`；状态与插件告警按子服独立触发并支持 `{{serverId}}` 变量、重试及可选 HMAC-SHA256 签名（`X-GBC-Timestamp` + `X-GBC-Signature-256`）。
  - **便携备份互通**：`/api/admin/backups/export` 与 `import` 完整覆盖 `servers`、`server_item_catalogs`、`user_server_stats`、`shop_items`、`coupons`、`plugin_tokens`、`ports`、`status_samples` 与 `status_alert_state`。

