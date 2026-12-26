<div align="center">
  <img src="source/web/images/logo-readme.png" alt="Gbcserver-Go logo" width="180">
  <h1>Gbcserver-Go</h1>
  <p>Player pages, administration, and plugin services for Minecraft Java servers.</p>
  <p><a href="README.md">简体中文</a> | <a href="https://github.com/zhenxun321/gbcserver-go/tree/cloudflare">Cloudflare Workers Free Edition</a> | <a href="https://github.com/zhenxun321/gbcserver-go/releases">Downloads and changelogs</a> | <a href="https://github.com/zhenxun321/gbcserver-plugins">Lightweight Plugin Edition</a></p>
</div>

> [!TIP]
> **No VPS or reverse proxy?**
> Try the dedicated [**`cloudflare` branch (Cloudflare Workers Free)**](https://github.com/zhenxun321/gbcserver-go/tree/cloudflare) — zero-server, no-credit-card deployment on Cloudflare Workers Free with SQLite Durable Objects, full `source/web/` reuse, and `GBCPlugin` L2 multi-server compatibility:
>
> [![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/zhenxun321/gbcserver-go/tree/cloudflare)  
> See the [**`cloudflare` branch guide**](https://github.com/zhenxun321/gbcserver-go/tree/cloudflare) for full setup, custom domain binding, HTTP mail, and `GBCPlugin` configuration.

Gbcserver-Go provides player login, check-ins, a points shop, server status, and administrator settings for Minecraft Java servers. The unified `GBCPlugin` provides whitelist synchronization, coupon redemption, and live item catalog sync.

![Player login page](source/web/images/readme-login.png)

## Features

- Player login, account details, daily check-ins, and a toggleable points shop
- Minecraft server status and seven-day history, including SRV records and an optional secret-authenticated port update webhook
- Optional SMTP mail service with visual/HTML templates, live previews, and test emails
- Status alerts via email and customizable webhooks (custom method, headers, outage/recovery templates, and one-click testing)
- Runtime settings, administrator accounts (with optional TOTP 2FA), plugin access token management, and GitHub release update checks
- Online SQLite auto-backup (`VACUUM INTO` + ZIP archiving) with scheduled retention and Admin UI download/delete controls, plus cross-platform size-capped `gbcserver.log` rotation and auto-cleanup with live Admin UI settings
- Whitelist, coupon redemption, and automatic item catalog sync through the unified multi-platform `GBCPlugin` (9 separate edition JARs covering Bukkit/Spigot/Paper/Purpur/Leaves/Folia `1.8.8–26.4.1`, Sponge `API 7 / 8 / 14`, Fabric `1.20.1 / 1.21.1`, Forge `1.20.1`, and NeoForge `1.21.1`; legacy dual plugins are no longer provided or supported since v1.0.9), using a unified `18094` internal listener with **L2 multi-server unified console** support (per-server node status matrix, per-server tokens/shop/coupons/item catalogs, player single-server or one-click all-server authorization) and an optional HTTPS public plugin gateway (with per-node CIDR allowlists, IP rate limiting, and auth-failure auto-ban)
- High-load pure-Go architecture (zero CGO, 23 native cross-platform targets) with SQLite read/write pool separation, in-memory config snapshots, pre-encoded JSON caches, pooled Gzip, and HTTPS HTTP/2

## Install

### Quick auto-install (recommended, interactive & unattended)

Run the command below in a terminal to launch the **interactive installation wizard** (guides you through version, mirror, install/data directories, HTTP port, startup/systemd mode, and upgrade/uninstall; press Enter to accept defaults):

Linux / macOS / BSD:

```sh
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh
```

Unattended mode (pass `-y` / `--yes` to skip prompts):

```sh
# Unattended: set HTTP port to 8080 and start in the background
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh -s -- --yes --port 8080 --start

# Unattended: install and start as a Linux systemd service (root)
curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sudo sh -s -- --yes --systemd
```

Windows PowerShell (5.1 & 7+, interactive wizard by default):

```powershell
irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex
```

For unattended Windows installs via `irm | iex`, set environment variables beforehand (e.g., `$env:GBC_NONINTERACTIVE='1'; $env:GBC_HTTP_PORT='8080'; $env:GBC_START='1'`), or download `install.ps1` and run `.\install.ps1 -Yes ...` (`.\install.ps1 -Help` for all options).

### Manual install

Alternatively, download and extract the ZIP for your platform from [GitHub Releases](https://github.com/zhenxun321/gbcserver-go/releases). The executable inside the ZIP is named `gbcserver.exe` on Windows and `gbcserver` on Linux:

```powershell
.\gbcserver.exe start --tray
```

```sh
./gbcserver start --background
```

Initial administrator setup is available only from the local machine. For remote deployment, use SSH port forwarding to open the administration page, then set the username and password. Two-factor authentication is optional during setup and can be enabled later in the administration settings. To enable it, add the displayed QR code to an authenticator and enter a verification code. Disabling it requires the administrator password and current verification code.

The default HTTP port is 80. If it is unavailable, set a high port before startup: run `.\gbcserver.exe httpport 8080` in Windows PowerShell or `./gbcserver httpport 8080` on Linux. If the service is already running, run `.\gbcserver.exe reload` in Windows PowerShell or `./gbcserver reload` on Linux after changing the port. Pass the same `--data-dir <directory>` to startup and configuration commands when using a custom data directory.

Game plugins are installed separately. See the plugin guides and deployment documentation in the repository.

## Windows security notice

Windows binaries use a self-signed code-signing certificate. Windows does not trust it by default and may show an unknown publisher or security warning.

## Help

See the [release notes](source/deploy/gbcserver-go发布说明.md), [deployment guide](source/deploy/部署说明.md), [API integration guide](source/deploy/API接口对接.md), [plugin guide](plugins/gbc-plugin/插件说明.md), and [contributing guide](CONTRIBUTING.md).

If you run a single small server and prefer not to host a standalone Go daemon, try the single-JAR lightweight edition [GBCServerPlugin](https://github.com/zhenxun321/gbcserver-plugins) with embedded SQLite and a built-in Web portal.
