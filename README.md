<div align="center">
  <img src="source/web/images/logo-readme.png" alt="Gbcserver-Go logo" width="180">
  <h1>Gbcserver-Go</h1>
  <p>面向 Minecraft Java 服务器的玩家网页、管理和插件服务。</p>
  <p><a href="README.en.md">English</a> | <a href="https://github.com/zhenxun321/gbcserver-go/tree/cloudflare">Cloudflare Workers 免费部署版</a> | <a href="https://github.com/zhenxun321/gbcserver-go/releases">下载与更新日志</a> | <a href="https://github.com/zhenxun321/gbcserver-plugins">轻量便携版（纯插件）</a></p>
</div>

> [!TIP]
> **没有独立服务器 / 不想折腾反代和证书？**
> 本项目提供专门的 [**`cloudflare` 分支（Cloudflare Workers 免费版）**](https://github.com/zhenxun321/gbcserver-go/tree/cloudflare)，免服务器、免绑卡即可直接部署上线，完整复用前端与 `GBCPlugin` 多服协议：
>
> [![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare)  
> 详细部署步骤、自定义域名（国内必看）与插件接入指南请查看 [**`cloudflare` 分支完整说明**](https://github.com/zhenxun321/gbcserver-go/tree/cloudflare)。

Gbcserver-Go 为 Minecraft Java 服务器提供玩家登录、签到、商城、状态查看和管理员配置功能，并支持白名单与兑换码插件。

![玩家登录页](source/web/images/readme-login.png)

## 能做什么

- 玩家登录、账户资料、每日签到与可独立启停的积分商城
- 查看游戏服务器状态和七天在线历史，支持 Minecraft SRV 记录与可选线路端口更新 Webhook（支持密钥鉴权）
- 可选 SMTP 邮件服务与可视化/HTML 邮件模板，支持实时预览与测试发送
- 状态监控与告警通知，支持邮件告警、自定义请求方法/请求头/消息模板的 Webhook 告警与一键测试
- 管理运行配置、管理员账户（含可选 TOTP 双重验证）、插件接入令牌与 GitHub 新版本检测
- 在线 SQLite 数据库自动热备（`VACUUM INTO` + ZIP 压缩），支持后台定时备份及管理端下载/删除；内置跨平台 `gbcserver.log` 定额轮转与自动清理（支持管理端热生效配置）
- 通过统一的 `GBCPlugin` 多平台插件/模组（支持 Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`、Sponge `API 7 / 8 / 14` 以及 Fabric `1.20.1 / 1.21.1`、Forge `1.20.1`、NeoForge `1.21.1`，按兼容范围分包提供 9 个独立发行 JAR；自 v1.0.9 起不再提供旧版双插件）提供白名单、兑换码与服务端物品库自动同步能力；默认统一 `18094` 单端口接入，支持 **L2 多服务器统一控制台**（多节点状态矩阵、分服令牌/商品/兑换码/物品库隔离、玩家单服或一键全服授权）以及可选的跨公网 HTTPS 受控插件入口（支持节点 CIDR 白名单、按 IP 限流与鉴权失败自动封禁）
- 基于 SQLite 读写分离连接池、内存配置快照、预序列化响应缓存、池化 Gzip 与 HTTPS HTTP/2 的高性能纯 Go 实现（零 CGO，覆盖 23 个跨平台原生构建目标）

## 安装

### 一键自动安装（推荐，支持交互式向导与无人值守）

在终端中运行以下命令即可启动**交互式安装向导**（逐步引导选择版本、下载代理、安装/数据目录、HTTP 端口、启动或 `systemd` 服务方式，支持升级与卸载；一路回车即按默认完成）：

Linux / macOS / BSD：

```sh
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh
```

无人值守（附加 `-y` / `--yes` 跳过交互，适合自动化脚本）：

```sh
# 无人值守：设为 8080 端口并后台启动
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh -s -- --yes --port 8080 --start

# 无人值守：Linux root 安装为 systemd 系统服务并立即启动
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sudo sh -s -- --yes --systemd
```

Windows PowerShell（支持 5.1 与 7+，默认进入交互式向导）：

```powershell
irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex
```

如需在 Windows 上无人值守安装，可先设置环境变量（例如 `$env:GBC_NONINTERACTIVE='1'; $env:GBC_HTTP_PORT='8080'; $env:GBC_START='1'`），或下载 `install.ps1` 后运行 `.\install.ps1 -Yes ...`（`.\install.ps1 -Help` 查看全部选项）。

### 手动安装

也可直接从 [GitHub Releases](https://github.com/zhenxun321/gbcserver-go/releases) 下载对应平台的 ZIP 并解压。ZIP 内的主程序名为 `gbcserver.exe`（Windows）或 `gbcserver`（Linux）：

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

首次管理员初始化仅允许本机连接。远程部署时请先用 SSH 端口转发访问管理页，再设置账户和密码。双重验证可暂不配置，之后可在管理员设置中启用。启用时请将二维码添加到身份验证器，并输入一次验证码确认；关闭时需要管理员密码和当前验证码。

默认 HTTP 端口为 80。若端口不可用，请在启动前设置为高位端口：Windows PowerShell 运行 `.\gbcserver.exe httpport 8080`，Linux 运行 `./gbcserver httpport 8080`。服务已运行时，改完端口后运行 `.\gbcserver.exe reload`（Windows PowerShell）或 `./gbcserver reload`（Linux）。使用自定义数据目录时，启动和设置命令都要传入相同的 `--data-dir <目录>`。

游戏插件需单独部署。请查看仓库中的插件说明和部署指南。

## Windows 安全提示

Windows 程序使用自签名代码签名证书。Windows 默认不信任该证书，可能显示未知发布者或安全警告。

## 获取帮助

请查看 [发布说明](source/deploy/gbcserver-go发布说明.md)、[部署指南](source/deploy/部署说明.md)、[API 对接说明](source/deploy/API接口对接.md)、[插件说明](plugins/gbc-plugin/插件说明.md) 与 [开发协作规范](CONTRIBUTING.md)。

如果只需给单台小型服务器快速部署、不想单独运行 Go 服务端，可使用单 JAR 轻量便携版 [GBCServerPlugin](https://github.com/zhenxun321/gbcserver-plugins)（内嵌 SQLite 与轻量 Web 门户）。
