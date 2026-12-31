# Gbcserver-Go v1.2.4

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态监控、管理页面和插件接口。

Gbcserver-Go provides player login, daily check-ins, a shop, status monitoring, an administration panel, and plugin APIs for Minecraft Java servers.

## 更新日志

- [游戏插件 `GBCPlugin v1.1.1`] **白名单强制接管原版白名单**：当 `modules.whitelist.enabled: true` 且插件启动成功时，全 9 个发行版（Bukkit / Bukkit-Legacy / Folia / Sponge API 7·8·14 / Fabric 1.20.1·1.21.1 / Forge 1.20.1 / NeoForge 1.21.1）在启动、`/gbc reload` 与心跳巡检阶段自动关闭游戏自带白名单，并在运行期拦截玩家与控制台执行的 `/whitelist`（含 `/minecraft:whitelist`）命令，彻底消除与原版 `white-list=true` 双重拦截冲突；配置无效启动失败或关闭 `modules.whitelist.enabled` 时不触碰原版白名单。
- [发布与打包] **插件与主程序部署包解耦**：23 个平台部署包 `gbcserver-<系统>-<架构>.zip` 不再重复内置游戏插件，仅保留主程序与服务端文档；统一插件 9 个发行版 JAR 与 `插件说明.md` 改为独立发布为 `GBCPlugin-v1.1.1.zip` 并统一纳入 `SHA256SUMS.txt` 校验清单，大幅缩减主程序部署包体积。

## Changelog

- [Minecraft Plugin `GBCPlugin v1.1.1`] **Mandatory Vanilla Whitelist Takeover**: When `modules.whitelist.enabled: true` and the plugin starts with valid configuration, all 9 editions (Bukkit / Bukkit-Legacy / Folia / Sponge API 7·8·14 / Fabric 1.20.1·1.21.1 / Forge 1.20.1 / NeoForge 1.21.1) automatically disable Minecraft's built-in whitelist on startup, `/gbc reload`, and periodic heartbeat checks, and block `/whitelist` (including `/minecraft:whitelist`) commands from players and console to eliminate double-whitelist conflicts. Vanilla whitelist remains untouched when startup validation fails or `modules.whitelist.enabled` is `false`.
- [Packaging & Release] **Standalone Plugin Archive**: The 23 platform archives (`gbcserver-<system>-<architecture>.zip`) no longer bundle Minecraft plugin JARs and now contain only the main binary and server guides. All 9 `GBCPlugin` JAR editions and `插件说明.md` are packaged into a dedicated `GBCPlugin-v1.1.1.zip` archive and included in `SHA256SUMS.txt`.

## 安装与启动

下载并解压 `gbcserver-<系统>-<架构>.zip`。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署请先用 SSH 端口转发打开管理员页面，再设置账户和密码。双重验证可暂不配置，登录后可在管理员设置中启用。默认 HTTP 端口为 80；端口不可用时，在启动前运行 `.\gbcserver.exe httpport 8080`（Windows PowerShell）或 `./gbcserver httpport 8080`（Linux）。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

游戏服务端统一插件/模组已独立打包为 `GBCPlugin-v1.1.1.zip`（根目录直接包含按平台与版本分包的 9 个独立 `GBCPlugin` JAR 与 `插件说明.md`，覆盖 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`；自 `v1.0.9` 起不再提供旧版双插件 `WhiteListSync` / `CouponPlugin`）。请按服务端平台单独下载并仅复制对应的 1 个 `GBCPlugin` JAR 到 `plugins/`（Bukkit 家族）或 `mods/`（Sponge / Fabric / Forge / NeoForge 家族）目录，按说明配置 listener 和 `all` 权限令牌。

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

The unified Minecraft plugin/mod editions are distributed separately in `GBCPlugin-v1.1.1.zip` (containing 9 edition JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`, plus `插件说明.md`; legacy dual plugins `WhiteListSync` and `CouponPlugin` are no longer provided or supported since `v1.0.9`). Download `GBCPlugin-v1.1.1.zip`, copy only the matching `GBCPlugin` JAR to your server's `plugins/` (Bukkit family) or `mods/` (Sponge / Fabric / Forge / NeoForge family) directory, and configure the listener and an `all`-scope token.

Windows binaries are signed with a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning. The signature does not mean Windows or security software trusts the program.
