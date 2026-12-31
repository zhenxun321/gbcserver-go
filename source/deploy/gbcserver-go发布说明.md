# Gbcserver-Go v1.2.3

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [管理后台] **开机自启按钮按实时状态动态显隐**：新增跨平台开机自启状态探测（Windows 检查当前用户 `Run` 注册表项、Linux 检查用户级 systemd 单元与系统级 systemd 托管状态），通过 `/api/admin/config` 与 `/api/admin/control` 返回 `serviceControl` 状态；已安装开机自启、已由系统级 systemd 托管或当前环境不支持时自动隐藏“安装开机自启”按钮，避免误操作混淆。
- [管理后台] **开关配置子项与跨模块联动显隐**：为所有带开关的配置项（正版 UUID 查询、HTTP 强制跳转 HTTPS、玩家防爆破锁定、公网插件入口、管理员 API 密钥、线路端口 Webhook 鉴权、自动检测更新间隔、定时自动备份间隔）补齐关闭时自动隐藏下属子项，并联动隐藏跨模块依赖项（关闭 SMTP 邮件时隐藏邮件告警卡片；关闭监控/邮件告警/恢复通知时隐藏对应邮件模板场景选项卡；所有告警渠道关闭时隐藏恢复通知开关），同时保留积分商城左侧管理入口及手动检查/备份所需配置项。
- [管理后台] **界面反馈与 I18N 修复**：修复首次初始化管理员提交后成功提示写入隐藏容器导致界面无反馈的问题；清理 `admin-legacy.js` 商城渲染中引用未定义函数的死代码分支；补齐管理后台版本号提示相关的英文翻译。
- [更新器] **版本检测重定向与镜像缓存修复**：允许 `CheckForUpdate` 跟随最多 5 次仅限 HTTPS 的重定向，并在修改 `updateCheckAPIBase` 镜像地址后自动失效旧的 Release/Asset 缓存链接；移除管理后台残留的旧版 `v1.1.9` 默认占位文案。
- [CLI] **命令行参数与多服令牌修复**：修复 `plugin-token` 子命令不支持 `--data-dir=<dir>` 等号写法的缺陷；`plugin-token issue --server-id` 支持校验已注册在 `servers` 表中的多服节点 ID；补齐 `plugin-token --help` 中 `--scope all` 说明，以及 `backup` / `update` 子命令遗漏的 `--lang en` 英文输出本地化。

## Changelog

- [Admin UI] **Dynamic Autostart Button Visibility**: Added cross-platform autostart status detection (Windows HKCU `Run` registry key, Linux user systemd unit and system-level systemd management detection) returned via `serviceControl` in `/api/admin/config` and `/api/admin/control`. Automatically hides the "Install startup task" button when autostart is already installed, managed by system systemd, or unsupported to prevent confusion.
- [Admin UI] **Conditional Config Fields & Cross-Module Tab Visibility**: Automatically hides dependent sub-fields when their parent toggles are disabled (online UUID lookup, HTTPS redirect, player login throttling, public plugin access, admin API keys, port webhook auth, auto-update interval, auto-backup interval) and links cross-module visibility (hiding the email alert card when SMTP mail is off, hiding outage/recovery mail template tabs when monitor/email/recovery alerts are off, and hiding the recovery alert switch when all alert channels are off) while preserving the Shop sidebar tab and manual update/backup fields.
- [Admin UI] **Feedback & I18N Fixes**: Fixed initial admin setup form writing its completion message only into a hidden container; removed dead code in `admin-legacy.js` referencing an undefined shop purchase handler; added missing English translations for admin version labels.
- [Updater] **HTTPS Redirects & Mirror Cache Invalidation**: Allowed up to 5 HTTPS-only redirects in `CheckForUpdate`, invalidated cached Release/Asset URLs when `updateCheckAPIBase` changes, and removed legacy `v1.1.9` fallback text in the admin UI.
- [CLI] **Argument Parsing, Multi-Server Token & Localization Fixes**: Fixed `plugin-token` to accept `--data-dir=<dir>`; updated `plugin-token issue --server-id` to allow registered multi-server node IDs from the `servers` table; documented `--scope all` in `plugin-token --help`; localized previously unlocalized `backup` and `update` CLI messages under `--lang en`.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

每个 ZIP 均包含统一插件/模组 `plugins/gbc-plugin/`（按平台与版本分包的 9 个独立 `GBCPlugin` JAR 与配置说明，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`），并附带服务部署与 API 对接文档（自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`，且不再受支持）。请按服务端平台仅复制对应的 1 个 `GBCPlugin` JAR 到 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录，按包内说明配置 listener 和 `all` 权限令牌。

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

Each ZIP includes the unified `GBCPlugin` editions under `plugins/gbc-plugin/` (9 separate JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`), together with deployment, API, and plugin setup guides (starting from `v1.0.9`, legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported). Copy only the matching `GBCPlugin` JAR to your server's `plugins/` (Bukkit family) or `mods/` (Sponge / Fabric / Forge / NeoForge family) directory, then configure the listener and an `all`-scope token using the included documentation.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
