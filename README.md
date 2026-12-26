<div align="center">
  <img src="source/web/images/logo-readme.png" alt="Gbcserver-Go logo" width="160">
  <h1>Gbcserver-Go · Cloudflare Workers 免费版</h1>
  <p>面向绝大多数 Minecraft 服主的零服务器、免绑卡、开箱即用网页与插件后端（<code>cloudflare</code> 分支）</p>
  <p>
    <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare">
      <img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare">
    </a>
  </p>
  <p>
    <a href="https://github.com/zhenxun321/gbcserver-go/tree/main">Go 自托管版（main 分支）</a> |
    <a href="https://github.com/zhenxun321/gbcserver-go/releases">下载 GBCPlugin 插件</a> |
    <a href="https://github.com/zhenxun321/gbcserver-plugins">纯插件便携版</a>
  </p>
</div>

本分支（`cloudflare`）将 Gbcserver-Go 后端完整移植为 **TypeScript + Hono + 单例 SQLite Durable Object + Workers Static Assets** 架构，专为**不想租 VPS、不想折腾反代和 SSL 证书的普通 Minecraft 服主**打造：

- **零服务器、零公网 IP 依赖**：MC 服务端只要能正常访问外网 HTTPS，即可通过 `GBCPlugin` 接入白名单、兑换码、物品库同步与多服心跳。
- **免绑卡直接上线**：默认使用 Cloudflare Workers Free 自带的 **SQLite Durable Object** 存储全部业务数据与图片资源（自动走边缘缓存），**不强制开通 R2，不需要绑定信用卡**。
- **前端与插件 100% 兼容**：直接复用 `source/web/` 前端页面，与 `v1.1.4` 的 `GBCPlugin`（含 L2 多服务器统一控制台）协议完全兼容。
- **长效稳定在免费额度内**：静态资源走 Workers Static Assets（**静态请求无限免费**）；登录会话、限流、验证码、节点心跳与排行榜/商城热点读缓存均驻留 Durable Object 内存，大幅压低每日 SQLite 写入次数。

---

## 一、部署步骤（3 种方式任选）

### 方式 1：一键部署（最简单，全程点鼠标）

1. 点击页面顶部的 **Deploy to Cloudflare** 按钮，或直接打开：
   `https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare`
2. 登录 Cloudflare 账号并授权 GitHub（Cloudflare 会自动在你的 GitHub 账号下创建一个副本仓库）。
3. 保持默认 Worker 名称（默认 `gbcserver`）与构建设置，点击 **Deploy**，约 1 分钟即可完成上线。

### 方式 2：Cloudflare 控制台关联 GitHub 自动部署（推荐，方便后续同步更新）

1. 在 GitHub 上 Fork 本仓库（确保包含 `cloudflare` 分支）。
2. 打开 [Cloudflare Dashboard](https://dash.cloudflare.com/) → **Workers & Pages** → **Create** → **Import a repository**。
3. 选择你 Fork 的 `gbcserver-go` 仓库，在分支中选择 **`cloudflare`**。
4. 构建命令留空，部署命令保持默认 `npx wrangler deploy`，点击 **Save and Deploy**。
5. 后续每次同步上游 `cloudflare` 分支，Cloudflare 会自动构建并更新上线。

### 方式 3：本地 Wrangler CLI 部署（适合二次开发）

需要本地安装 Node.js 20+：

```bash
git clone -b cloudflare https://github.com/zhenxun321/gbcserver-go.git
cd gbcserver-go
npm install
npx wrangler login
npx wrangler deploy
```

---

## 二、绑定自定义域名（国内服主强烈建议）

> **注意**：Cloudflare 默认分配的 `*.workers.dev` 域名在中国大陆地区经常被阻断或极不稳定。面向国内玩家或国内 MC 服务端使用时，**强烈建议绑定自己的域名**。

1. 将你的域名 DNS 托管到 Cloudflare（免费计划即可）。
2. 进入 Cloudflare Dashboard → **Workers & Pages** → 点击刚部署的 `gbcserver` Worker。
3. 打开 **Settings** → **Domains & Routes** → 点击 **Add** → 选择 **Custom Domain**。
4. 填写子域名（例如 `mc.yourdomain.com`）并确认，通常几十秒内会自动签发 HTTPS 证书并生效。

---

## 三、首次初始化与后台基础配置

### 1. 初始化管理员账户

1. 浏览器访问 `https://你的域名/admin`（会自动跳转到 `/admin/`）。
2. 首次运行会显示「初始化管理员」表单，填写管理员用户名与 **8–72 字节**的密码并提交即可完成初始化。

> **可选安全加固（`ADMIN_SETUP_TOKEN`）**：如果你担心上线后到手动初始化之间的短暂窗口被他人抢注，可在 Cloudflare Worker 的 **Settings → Variables and Secrets** 中预先添加名为 `ADMIN_SETUP_TOKEN` 的 Secret。
> **注意**：当前网页初始化表单未提供令牌输入框；设置该 Secret 后，需通过命令行/API 完成初始化（携带请求头 `X-Setup-Token` 或 JSON 字段 `setupToken`），初始化完成后删除该 Secret 即可：
>
> ```bash
> curl -X POST "https://你的域名/api/admin/setup" \
>   -H "Content-Type: application/json" \
>   -H "X-Setup-Token: 你的ADMIN_SETUP_TOKEN" \
>   -d '{"username":"admin","password":"YourStrongPassword123!"}'
> ```

### 2. 修改后台入口与开启双重验证（推荐）

登录 `/admin/` 后，在 **运行配置 → 安全防护与访问控制** 中可以：

- **自定义后台路径（`adminPath`）**：例如改为 `/my-console`，保存后原 `/admin/` 立即失效并返回 `404`，新后台地址为 `https://你的域名/my-console/`。
- **开启 TOTP 双重验证**：扫描二维码或手动输入 Base32 密钥绑定到验证器 App（如 Google Authenticator / 微软验证器），内置防重放保护。
- **查看托管状态与今日配额**：运行配置页顶部会自动显示 Cloudflare 托管状态条，实时展示当前媒体存储模式（SQLite 内置 / R2）以及当日 UTC 估算请求数与写入行数。

---

## 四、接入 Minecraft 服务端插件（GBCPlugin）

1. 从 [GitHub Releases](https://github.com/zhenxun321/gbcserver-go/releases) 下载对应服务端平台的 `GBCPlugin` JAR（分包提供 9 个独立发行版，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`），仅将对应的 1 个 JAR 放入服务端 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录并启动一次生成配置文件。
2. 登录网页管理后台 → **服务器管理**：确认默认服务器（`default`）或按需新增多个子服（如 `survival`、`skyblock`）。
3. 进入 **插件接入**：选择目标服务器，生成一个 `scope=all` 的插件令牌并复制。
4. 编辑 Minecraft 服务端 `plugins/GBCPlugin/config.yml`（只需填写 `api-url` 和 `plugin-token`，**无需**单独填写服务器 ID，后端已将令牌与目标服务器绑定）：

```yaml
api-url: "https://mc.yourdomain.com/plugin-api"
plugin-token: "粘贴你刚生成的插件令牌"
request-timeout-seconds: 3

modules:
  whitelist:
    enabled: true
    heartbeat-interval-seconds: 30
  coupon:
    enabled: true
    max-item-amount: 2304
```

5. 重载或重启 Minecraft 服务端，在管理后台「插件接入」与「服务器管理」中看到节点在线状态即表示接入成功。

> 如需修改插件路径前缀，可在后台 **运行配置 → 公网插件入口路径前缀** 调整（默认 `/plugin-api`），并同步更新 `config.yml` 中的 `api-url`。

---

## 五、配置 HTTP 邮件服务（可选）

Cloudflare Workers 运行时不支持传统 25/465/587 原始 TCP SMTP 连接。登录后台 → **运行配置 → 邮件服务（Cloudflare HTTP 通道）**，开启邮件开关后可任选以下发信方式：

### 方式 A：Resend API（推荐，个人/中小服免费额度够用）

1. 注册 [Resend](https://resend.com/)（免费版提供 3,000 封/月、100 封/天），验证你的发信域名并生成 API Key（`re_...`）。
2. 在后台选择 **Resend API**，填写 `Resend API Key`、`发件人名称` 与已验证域名的 `发件地址` 并保存。

### 方式 B：自定义 HTTP Webhook

选择 **自定义 HTTP Webhook**，填入接收地址 `邮件 Webhook URL` 与可选 `Webhook 密钥`。发信时 Worker 会向该地址发送 `POST` 请求（`Content-Type: application/json`）；若配置了密钥，会同时附带请求头 `Authorization: Bearer <密钥>` 与 `X-Webhook-Secret: <密钥>`。请求体 JSON 格式如下：

```json
{
  "scene": "register",
  "to": "player@example.com",
  "from": "noreply@example.com",
  "fromName": "GBC Server",
  "subject": "【Gbcserver-Go】注册验证码",
  "html": "<div>...</div>",
  "text": "纯文本内容",
  "username": "Steve",
  "code": "123456",
  "timestamp": "2026-12-22T15:00:00.000Z"
}
```

---

## 六、玩家端日常使用说明

- **玩家入口**：访问 `https://你的域名/`（自动跳转至 `/login.html`）。
- **核心功能**：
  - 玩家注册、登录、修改密码与邮箱验证码（开启邮件通道后生效）；
  - 上传与更换头像、查看个人资料与签到历史；
  - 每日签到领取积分（支持后台自定义 `signTimezoneOffset` 时区偏移）与积分排行榜；
  - 积分商城浏览与原子扣分兑换（生成兑换码，在游戏内通过 `GBCPlugin` 兑换发放物品）；
  - 多服白名单授权（支持单服授权或一键全服授权）。

---

## 七、图片存储模式与可选 R2 升级

| 存储模式 | 是否需要绑卡 | 单文件限制 | 总容量上限 | 适用场景 |
| --- | --- | --- | --- | --- |
| **SQLite 内置存储（默认）** | **不需要** | 头像 ≤ 256 KB，商品图 ≤ 512 KB | 200 MB | 绝大多数中小型服务器，开箱即用 |
| **R2 对象存储（可选）** | 需要开通 R2 | 头像 ≤ 256 KB，商品图 ≤ 512 KB | R2 免费 10 GB/月（免流量费） | 玩家众多、商品图丰富的大型服务器 |

两种模式均通过 `/avatars/:filename` 与 `/items/:filename` 对外提供访问，自动附带 `Cache-Control: public, max-age=31536000, immutable` 并接入 Cloudflare Cache API 缓存（覆盖或删除图片时自动清理边缘缓存）。

### 升级到 R2 的步骤

1. 在 Cloudflare Dashboard → **R2 Object Storage** 创建一个 Bucket（例如 `gbcserver-media`）。
2. 取消 `wrangler.jsonc` 底部 `r2_buckets` 的注释（或在 Worker 控制台 **Settings → Bindings** 中添加变量名为 `MEDIA_BUCKET` 的 R2 Bucket 绑定）并重新部署。
3. 刷新后台 **运行配置**，顶部提示条显示 `R2 对象存储（已绑定 MEDIA_BUCKET）` 即切换成功。

---

## 八、Cloudflare 免费版额度参考与架构差异

### 免费版限额与优化

| 资源项 | Cloudflare Free 限额 | 本分支优化方式 |
| --- | --- | --- |
| Workers 静态资源请求 | **无限免费** | `source/web/` 全量由 Workers Static Assets 托管 |
| Workers 动态 API 请求 | 100,000 次/天 | 边缘缓存媒体与短周期读缓存，后台实时展示今日估算用量 |
| Durable Object SQLite 读取 | 5,000,000 行/天 | 排行榜（20 秒）/ 商城列表（15 秒）走 DO 内存缓存 |
| Durable Object SQLite 写入 | 100,000 行/天 | 会话、防爆破限流、验证码、节点心跳均驻留内存，仅持久化业务数据落盘 |
| Durable Object 存储空间 | 5 GB / 账号（单 DO 1 GB） | SQLite 内置媒体模式硬限 200 MB，留足业务表空间 |
| 单次请求 CPU 时间 | 10 ms | 原生 Web Crypto `PBKDF2-SHA256`（100,000 轮，< 3 ms） |

### 与 Go 自托管版（`main` 分支）的主要差异

| 能力项 | Go 自托管版（`main`） | Cloudflare Workers 版（`cloudflare`） |
| --- | --- | --- |
| 邮件发送 | 传统 TCP SMTP（25/465/587） | HTTP 通道（Resend API / 自定义 Webhook） |
| 图片存储 | 本地磁盘 | 默认 SQLite BLOB（免绑卡）+ 可选 R2 绑定 |
| 密码哈希 | bcrypt | Web Crypto PBKDF2-SHA256（旧 bcrypt 账号会自动提示重置密码） |
| 服务器状态页探活（`/api/serverStatus`） | 支持 MC 协议与外部 API 定时探活 | 默认关闭外部探活（避免消耗免费版子请求额度）；定时触发器 `*/5 * * * *` 仅执行过期租约与内存维护清理 |
| 完整备份导入导出 | 支持（ZIP 含 SQLite + `data.json` + 媒体） | 支持导出/导入跨端完整 ZIP（含 `data.json` + 媒体），与 Go v1.1.5+ 双向互通 |
| 手动更新 | 一键下载 Release ZIP 校验 SHA256 原地替换重启 | 支持 **GitHub 上游同步**（配置 `cfGithubRepo` + `cfGithubToken`，Fork 自动 `merge-upstream`，独立副本自动触发 `sync-cloudflare.yml`）与 **Cloudflare Deploy Hook** 双通道，点击「拉取更新并部署」一键从 GitHub/Cloudflare 拉取更新 |

---

## 九、常见问题排查

- **国内打开 `*.workers.dev` 提示连接超时或被重置？**
  请按「二、绑定自定义域名」绑定自己的域名，不要直接把 `*.workers.dev` 发给国内玩家或填入 MC 插件。
- **访问 `/admin.html` 提示 404？**
  这是正常的安全隔离行为。请访问 `/admin`（会自动跳转到 `/admin/`）或你自定义的 `adminPath`（如 `/my-console/`）。
- **`GBCPlugin` 连接失败？**
  1. 确认 `config.yml` 中 `api-url` 使用 `https://` 且路径前缀与后台一致（默认 `https://你的域名/plugin-api`）；
  2. 确认令牌未过期、未吊销且勾选了对应模块权限（建议 `scope=all`）；
  3. 如果后台填写了 `插件源 IP 白名单（CIDR）`，请确认包含了 MC 服务器的出口公网 IP（不限制时留空即可）。

---

## 十、本地开发与测试

```bash
npm install
npm run typecheck   # TypeScript 类型检查
npm test            # 在真实 workerd + SQLite Durable Object 中运行全量集成测试
npm run dev         # 启动本地 Wrangler 预览服务
```
