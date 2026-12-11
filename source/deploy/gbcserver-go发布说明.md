# Gbcserver-Go v1.0.4

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [新增] 运行配置增加独立可选功能开关：支持按需启停积分商城（`shopEnabled`）、线路端口更新 Webhook（`portWebhookEnabled` / `webhookPath`）与 SMTP 邮件服务（`mailEnabled`）。
- [新增] 状态告警通知升级为平铺式独立开关卡片，告警 Webhook 支持自定义请求方法（`POST`/`PUT`）、自定义请求头、离线/恢复消息模板、变量一键插入及一键测试发送（`POST /api/admin/alert/webhook/test`）。
- [新增] 状态监控支持可选 Minecraft SRV 记录解析，并在解析失败时使用回退端口；SRV 线路不接受端口 Webhook 更新。
- [新增] SMTP 邮件支持可视化模板和自定义 HTML 模板，可预览并发送测试邮件，覆盖注册验证、密码重置和状态告警。
- [新增] 管理端危险操作统一使用二次确认，并用语义颜色区分危险、警告和成功操作。
- [更新] 管理端下拉菜单支持键盘操作；补齐 Material 3 动效与中英文动态翻译，并支持减少动态效果设置。
- [修复] 修复兑换码状态列未居中及多处管理端布局问题；清理已弃用的 CSS 写法并改善 HTML 语义。

## Changelog

- [Added] Independent feature switches in Runtime settings for the points shop (`shopEnabled`), port update webhook (`portWebhookEnabled` / `webhookPath`), and SMTP mail service (`mailEnabled`).
- [Added] Flat status alert toggle cards with customizable alert webhooks (`POST`/`PUT`, custom headers, outage/recovery payload templates, clickable variable chips, and test delivery via `POST /api/admin/alert/webhook/test`).
- [Added] Optional Minecraft SRV resolution for status monitoring, with a fallback port when lookup fails. SRV targets do not accept port webhook updates.
- [Added] Visual and custom HTML email templates with previews and test emails for registration, password resets, and status alerts.
- [Added] A shared confirmation dialog for dangerous admin actions, with semantic colors for dangerous, warning, and successful operations.
- [Updated] Added keyboard support to admin dropdowns, completed Material 3 motion and dynamic Chinese/English translations, and honored reduced-motion preferences.
- [Fixed] Centered the coupon status column, corrected admin layouts, removed deprecated CSS usage, and improved HTML semantics.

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
