# 开发与协作规范（Contributing Guide）

本规范适用于 `Gbcserver-Go` 开源仓库的长期维护与协作。所有提交与版本发布均需遵守以下架构约束、安全红线与文档同步门禁，避免代码与文档产生漂移。

## 1. 仓库结构与单一真源

- **Go 服务端源码**：位于 `source/`（模块 `gbcserver/source`，要求 **Go 1.26+**，保持纯 Go **零 CGO**，确保 23 个跨平台原生构建目标可用）。
- **版本号唯一真源**：`source/internal/version/version.go` 中的 `Current` 常量（不带 `v` 前缀）。
- **内嵌前端唯一真源**：`source/web/` 与 `source/web/embed.go`（直接通过 `go:embed` 嵌入，不维护第二份网页副本）。
  - 新增前端静态资源时，须同步更新 `source/web/embed.go` 的 `go:embed` 清单；若属于受保护的管理端脚本/样式，必须同步加入 `isProtectedAdminAsset`。
  - `source/web/images/logo.png` 为程序内嵌 logo；`source/web/images/readme-login.png` 与 `logo-readme.png` 仅供 README 展示，不嵌入二进制。
- **统一游戏插件**：位于 `plugins/gbc-plugin/`（`GBCPlugin`，Java 8 / Spigot 1.13+ API，兼容 Spigot/Paper/Purpur/Leaves/Folia）。自 `v1.0.9` 起仅维护并提供统一插件，不再新增或恢复旧版双插件（`WhiteListSync` / `CouponPlugin`）。
- **用户文档与接口契约**：
  - `README.md` / `README.en.md`
  - `openapi.yaml`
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
   - 除 `GET /healthz`、`GET /api/admin/minecraft-items` 与静态资源外，Web/Admin API 默认采用 POST-only（`allowLegacyGetAPI=false`）与请求头 Session（`allowLegacyQuerySession=false`）。
   - 内网插件端口（默认 `127.0.0.1:18094`，旧版独立 `18095` 默认停用）仅允许 loopback/私网/link-local 地址直连，不信任 `X-Forwarded-For`，认证采用每服独立 Bearer Token（推荐 `scope=all`）并绑定 `serverID`。
   - 白名单预登录坚持 fail-closed；兑换码重试必须复用同一个 `requestId` 实现幂等。
3. **前端与数据库约束**：
   - 第三方前端依赖须随包本地化并保留许可证文件，避免运行时拉取不可控外链。
   - 网页 i18n 仅翻译完整固定文案，不得对动态玩家名、商品名、服务器名执行子串替换。
   - 涉及账户创建、签到、商城购买、兑换码核销的状态变更必须在单个 SQLite 事务内完成；新增表结构或字段必须通过 `source/internal/store/schema.go` 顺序迁移。
   - 敏感配置（密码哈希、TOTP secret、SMTP 密码、告警 Webhook 地址/密钥/请求头）在读取接口中仅返回 `*Configured` 布尔标志，留空提交保持原值。
4. **打包与提交禁止项**：
   - 严禁提交运行数据、凭据或密钥（`config.json`、`*.db`、`*.sqlite`、`server.key`、`server.pem`、`*.pfx`、`avatars/`、`source/web/items/`）。
   - 严禁提交本地构建缓存、临时测试目录或仅用于内部运维/交接的文档（已在 `.gitignore` 中排除）。

## 3. 本地开发与验证

修改 Go 源码、前端脚本或插件后，提交前请完成以下检查：

```sh
# 1. Go 格式化、静态检查与全量单测
cd source
go fmt ./...
go vet ./...
go test ./...

# 2. 前端脚本语法检查（需 Node.js）
node --check web/player.js
node --check web/admin-legacy.js
node --check web/admin-config.js
node --check web/admin-tokens.js
node --check web/status-page.js
node --check web/theme.js
node --check web/i18n.js

# 3. 统一插件打包验证（需 JDK 8+ 与 Maven 3.9+）
cd ..
mvn -f plugins/gbc-plugin/pom.xml clean package
```

## 4. 文档时效性同步门禁（发版前必查）

为避免文档落后于代码，凡涉及接口增删、配置项变化、插件协议调整、启动命令或版本发布，必须在同一轮变更中核对并同步以下文件：

- [ ] `source/internal/version/version.go` 版本号已更新。
- [ ] `openapi.yaml` 的 `info.version`、路径、请求/响应体与源码路由（`source/internal/httpapi/server.go`、`source/internal/plugin/handler.go`）一致。
- [ ] `source/deploy/API接口对接.md` 已同步新增或变更的接口、请求头、错误码与配置字段。
- [ ] `source/deploy/部署说明.md` 已同步目录结构、CLI 命令、运行配置项、监听端口与运维策略，且启动脚本（`source/deploy/linux/*`、`source/deploy/windows/*`）默认数据目录与文档一致（`gbcserver`）。
- [ ] `plugins/gbc-plugin/插件说明.md` 与 `GBCPlugin.java` / `config.yml` / `plugin.yml` 行为一致。
- [ ] `source/deploy/gbcserver-go发布说明.md` 已更新为当前版本的双语更新日志与安装说明。
- [ ] `README.md` 与 `README.en.md` 核心特性摘要与链接准确无死链。
