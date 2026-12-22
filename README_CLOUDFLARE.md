# Gbcserver-Go · Cloudflare Workers 免费版部署指南

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare)

`cloudflare` 分支是专为**大多数 Minecraft 服主**设计的零服务器、零运维托管版本，可直接部署到 **Cloudflare Workers 免费版（Free Plan）**，完整复用 `source/web/` 前端页面并与 `GBCPlugin`（含 L2 多服务器架构）完全兼容。

---

## 为什么选择 Cloudflare Workers 免费版？

- **零服务器、零公网 IP 要求**：你的 Minecraft 服务端只需能出网访问 HTTPS，即可接入白名单、兑换码、物品库同步与多节点心跳，无需给网页端单独租 VPS 或折腾内网穿透/证书。
- **免绑卡开箱即用**：默认使用 **SQLite Durable Object** 存储全部业务表与图片资源（自动通过 Cloudflare 边缘缓存加速），不强制开通 R2 对象存储，**无需绑定信用卡**即可直接上线。
- **长效稳定在免费额度内**：
  - 静态页面与前端资源由 **Workers Static Assets** 托管，**静态请求不计入免费额度（无限免费）**；
  - 登录会话、防爆破限流、验证码、心跳追踪、排行榜与商城短缓存全部驻留 Durable Object 内存，大幅降低每日 SQLite 写入行数，中小规模服务器可长期稳定运行在免费版限额内。

---

## 快速部署（3 种方式任选）

### 方式一：一键部署（最简单，无需命令行）

1. 点击本页顶部的 **Deploy to Cloudflare** 按钮（或直接访问：`https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare`）。
2. 登录你的 Cloudflare 账号，授权 GitHub 仓库（Cloudflare 会自动在你的 GitHub 账号下 Fork 一份仓库）。
3. 保持默认配置直接点击 **Deploy**，等待约 1 分钟即可完成上线。

### 方式二：Cloudflare 控制台关联 GitHub 自动部署（推荐，方便后续同步更新）

1. 先在 GitHub 上 Fork 本仓库，确认包含 `cloudflare` 分支。
2. 进入 [Cloudflare Dashboard](https://dash.cloudflare.com/) → **Workers & Pages** → **Create** → **Import a repository**。
3. 选择你 Fork 的 `gbcserver-go` 仓库，在分支设置中选择 **`cloudflare`**。
4. 构建命令留空（或使用 `npm ci`），部署命令保持默认 `npx wrangler deploy`，点击 **Save and Deploy**。
5. 之后每次同步上游 `cloudflare` 分支代码，Cloudflare 都会自动重新构建并发布。

### 方式三：本地 Wrangler CLI 部署（适合开发者自定义）

需要本地安装 Node.js 20+：

```bash
git clone -b cloudflare https://github.com/zhenxun321/gbcserver-go.git
cd gbcserver-go
npm install
npx wrangler login
npx wrangler deploy
```

---

## 强烈建议：绑定自定义域名（国内服主必看）

> **重要提示**：Cloudflare 默认分配的 `*.workers.dev` 域名在中国大陆地区经常无法直连或极不稳定。**强烈建议所有面向国内玩家的服主绑定一个自己的域名**。

1. 将你的域名托管到 Cloudflare DNS（免费）。
2. 打开 Cloudflare Dashboard → **Workers & Pages** → 点击刚部署的 `gbcserver` Worker。
3. 进入 **Settings** → **Domains & Routes** → 点击 **Add** → 选择 **Custom Domain**。
4. 输入子域名（例如 `mc.yourdomain.com`）并确认。Cloudflare 会在几十秒内自动签发 HTTPS 证书并生效。

---

## 首次初始化与日常配置

### 1. 初始化管理员账户

1. 访问 `https://你的域名/admin`。
2. 首次运行会自动进入「初始化管理员」界面，设置管理员用户名与至少 8 位密码。
3. **（可选安全加固）** 如果担心部署后到初始化之间的短暂窗口被他人抢注，可以在 Cloudflare Worker 的 **Settings → Variables and Secrets** 中提前添加 Secret：`ADMIN_SETUP_TOKEN`（任意随机字符串），并在首次初始化时通过请求头 `X-Admin-Setup-Token` 或页面初始化流程配合使用；初始化完成后即可移除该 Secret。

### 2. 配置邮件服务（可选）

Cloudflare Workers 运行时不支持传统 25/465/587 原始 TCP SMTP 发信，本分支已内置 **HTTP 邮件通道**，可在 `/admin` → **运行配置** → **邮件服务（Cloudflare HTTP 通道）** 中直接配置：

- **Resend API（推荐）**：注册 [Resend](https://resend.com/)（免费版提供 3,000 封/月、100 封/天），将发信通道选为 **Resend API**，填入 `Resend API Key`、`发件人名称` 与已验证域名的 `发件地址` 即可。
- **自定义 HTTP Webhook**：如果你已有自建发信接口或第三方中转服务，可选 **自定义 HTTP Webhook**，填入 `邮件 Webhook URL` 与可选 `Webhook 密钥`（将以 `Authorization: Bearer <secret>` 发送标准 JSON `{ to, subject, html, text, fromName, fromAddress }`）。

### 3. 接入 Minecraft 服务端插件（GBCPlugin）

1. 在管理后台 `/admin` → **服务器管理** 确认默认服务器 ID（例如 `default`），再进入 **插件接入** 生成一个新的插件令牌（Token）。
2. 打开你的 Minecraft 服务端 `plugins/GBCPlugin/config.yml`，将后端地址指向你的 Cloudflare 域名与公网插件前缀（默认 `/plugin-api`）：
   - 例如：`https://mc.yourdomain.com/plugin-api`
   - 填入刚刚生成的服务器 ID 与插件令牌。
3. 重载或重启 Minecraft 服务端，在后台「插件接入」与「服务器管理」中即可看到节点在线心跳。

---

## 可选升级：启用 R2 对象存储

默认免绑卡模式下，玩家头像（单张 ≤ 256 KB）与商城商品图（单张 ≤ 512 KB）保存在 SQLite Durable Object 中（总配额 200 MB），并自动走 Cloudflare Cache API 缓存，绝大多数中小型服务器已完全够用。

如果你的服务器玩家众多、图片资源超过 200 MB，且已在 Cloudflare 开通 R2（免费版每月 10 GB 存储、免流量费）：

1. 在 Cloudflare Dashboard → **R2 Object Storage** 创建一个 Bucket（例如 `gbcserver-media`）。
2. 取消注释 `wrangler.jsonc` 中的 `r2_buckets` 配置（或在 Worker 控制台 **Settings → Bindings** 中添加名为 `MEDIA_BUCKET` 的 R2 绑定），重新部署即可自动切换为 R2 存储模式。

---

## Cloudflare 免费版额度参考

| 资源项 | Cloudflare Free 限额 | 本项目优化策略 |
| --- | --- | --- |
| Workers 静态资源请求 | **无限免费** | `source/web/` 全量走 Workers Static Assets |
| Workers 动态 API 请求 | 100,000 次/天 | 边缘缓存媒体与短周期读缓存，后台实时展示今日估算用量 |
| Durable Object SQLite 读取 | 5,000,000 行/天 | 排行榜/商城热点读内存缓存（15–20 秒） |
| Durable Object SQLite 写入 | 100,000 行/天 | 会话、限流、验证码、心跳均驻留内存，仅持久化业务数据落盘 |
| Durable Object 存储空间 | 5 GB / 账号（单 DO 1 GB） | SQLite 内置媒体模式硬限制 200 MB，留足业务表空间 |
| 单请求 CPU 时间 | 10 ms | 使用 Web Crypto 原生 `PBKDF2-SHA256`（< 3 ms）替代纯 JS bcrypt |

---

## 与 Go 自托管版的主要差异

| 能力项 | Go 自托管版（`main` 分支） | Cloudflare Workers 版（`cloudflare` 分支） |
| --- | --- | --- |
| 运行环境 | Linux / Windows / macOS 独立二进制 | Cloudflare Workers + SQLite Durable Object |
| 邮件发送 | 传统 SMTP（TCP 25/465/587） | HTTP 通道（Resend API / 自定义 Webhook） |
| 图片存储 | 本地文件系统 | 默认 SQLite BLOB（免绑卡）+ 可选 R2 绑定 |
| 密码哈希 | bcrypt | Web Crypto PBKDF2-SHA256（自动识别旧 bcrypt 提示重置） |
| 本地磁盘热备 / 自更新 / 进程重启 | 支持 | 由 Cloudflare 托管平台接管（后台提供友好提示） |
| 前端页面与 `GBCPlugin` 协议 | 完整支持 | **100% 复用并兼容** |
