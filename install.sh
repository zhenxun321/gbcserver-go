#!/bin/sh
# GBC Server (gbcserver-go) interactive & unattended installer for Linux, macOS, FreeBSD, OpenBSD, NetBSD, and illumos.
# Interactive (default when a TTY is attached):
#   curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh
# Unattended:
#   curl -fsSL https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.sh | sh -s -- --yes --port 8080 --start

set -eu

REPO="${GBC_REPO:-zhenxun321/gbcserver-go}"
VERSION="${GBC_VERSION:-}"
MIRROR="${GBC_MIRROR:-}"
INSTALL_DIR="${GBC_INSTALL_DIR:-}"
BIN_DIR="${GBC_BIN_DIR:-}"
DATA_DIR="${GBC_DATA_DIR:-}"
HTTP_PORT="${GBC_HTTP_PORT:-}"
DO_START="${GBC_START:-0}"
DO_SYSTEMD="${GBC_SYSTEMD:-0}"
DO_AUTOSTART="${GBC_AUTOSTART:-0}"
DO_UNINSTALL=0
DO_PURGE=0
SHOW_HELP=0
SKIP_CHECKSUM="${GBC_SKIP_CHECKSUM:-0}"
NON_INTERACTIVE="${GBC_NONINTERACTIVE:-0}"
FORCE_INTERACTIVE=0
UI_LANG="${GBC_LANG:-}"
SERVICE_USER="${GBC_SERVICE_USER:-gbcserver}"
TMP_DIR=""
PROMPT_RESULT=""

normalize_locale_candidate() {
    case "$1" in
        ''|C|C.*|POSIX|POSIX.*) return 1 ;;
        *) printf '%s' "$1"; return 0 ;;
    esac
}

detect_lang() {
    if [ -n "$UI_LANG" ]; then
        case "$UI_LANG" in
            zh*|ZH*) UI_LANG="zh" ;;
            *)       UI_LANG="en" ;;
        esac
        return
    fi

    _loc=""
    for _cand in "${LC_ALL:-}" "${LC_MESSAGES:-}" "${LANG:-}" "${LANGUAGE:-}"; do
        if _loc="$(normalize_locale_candidate "$_cand")"; then
            break
        fi
        _loc=""
    done

    # On macOS, terminal shells may have unset or C/POSIX locale env vars; fall back to system preferences.
    if [ -z "$_loc" ] && [ "$(uname -s 2>/dev/null || true)" = "Darwin" ] && command -v defaults >/dev/null 2>&1; then
        _mac_loc="$(defaults read -g AppleLocale 2>/dev/null || true)"
        if _loc="$(normalize_locale_candidate "$_mac_loc")"; then
            :
        else
            _mac_langs="$(defaults read -g AppleLanguages 2>/dev/null | tr -d '()"\n\r ' | cut -d',' -f1 || true)"
            _loc="$(normalize_locale_candidate "$_mac_langs" || true)"
        fi
    fi

    case "$_loc" in
        zh*|ZH*) UI_LANG="zh" ;;
        *)       UI_LANG="en" ;;
    esac
}

t() {
    if [ "$UI_LANG" = "zh" ]; then
        printf '%s' "$1"
    else
        printf '%s' "$2"
    fi
}

log_info() {
    printf '[gbcserver] %s\n' "$*"
}

log_warn() {
    printf '[gbcserver] %s%s\n' "$(t '警告：' 'WARNING: ')" "$*" >&2
}

log_err() {
    printf '[gbcserver] %s%s\n' "$(t '错误：' 'ERROR: ')" "$*" >&2
}

die() {
    log_err "$*"
    exit 1
}

cleanup() {
    if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
        rm -rf "$TMP_DIR"
    fi
}

trap cleanup EXIT INT TERM

print_help() {
    if [ "$UI_LANG" = "zh" ]; then
        cat <<'EOF'
GBC Server (gbcserver-go) 交互式与无人值守安装脚本

用法：
  install.sh [选项]

选项：
  -i, --interactive     强制进入交互式安装向导（需要可用 TTY）。
  -y, --yes             无人值守模式；直接使用默认值或已传入参数，不弹出交互提示。
  --non-interactive     同 --yes。
  --lang <zh|en>        指定安装提示语言（默认自动检测系统语言环境）。
  --version <tag>       安装指定发布版本（如 v1.2.6）。默认安装最新正式版。
  --mirror <url>        GitHub 下载代理前缀（如 https://gh-proxy.com/）。
  --install-dir <dir>   主程序、文档与 GBCPlugin 插件安装目录。
                        默认：root 为 /opt/gbcserver，普通用户为 $HOME/.local/share/gbcserver。
  --bin-dir <dir>       gbcserver 命令软链接目录。
                        默认：root 为 /usr/local/bin，普通用户为 $HOME/.local/bin。
  --data-dir <dir>      自定义运行数据目录（用于 httpport/start/systemd）。
  --port <port>         安装后设置 HTTP 端口（执行 gbcserver httpport <port>）。
  --start               安装完成后立即在后台启动 gbcserver。
  --systemd             （仅 Linux root）安装并启动系统服务 gbcserver.service。
  --autostart           配置当前用户开机自启（执行 gbcserver install-autostart）。
  --uninstall           停止并卸载 gbcserver 主程序、软链接及 systemd 服务。
  --purge               配合 --uninstall 使用，同时删除运行数据目录。
  --skip-checksum       跳过 SHA256SUMS.txt 校验（仅用于无校验清单的旧版发行版）。
  -h, --help            显示此帮助信息。

环境变量：
  GBC_REPO, GBC_VERSION, GBC_MIRROR, GBC_INSTALL_DIR, GBC_BIN_DIR, GBC_DATA_DIR,
  GBC_HTTP_PORT, GBC_START=1, GBC_SYSTEMD=1, GBC_AUTOSTART=1, GBC_SKIP_CHECKSUM=1,
  GBC_NONINTERACTIVE=1, GBC_LANG
EOF
    else
        cat <<'EOF'
GBC Server (gbcserver-go) Interactive & Unattended Installer

Usage:
  install.sh [options]

Options:
  -i, --interactive     Force interactive installation wizard (requires a TTY).
  -y, --yes             Non-interactive mode; accept defaults / passed flags without prompts.
  --non-interactive     Alias for --yes.
  --lang <zh|en>        Set installer prompt language (auto-detected from system locale by default).
  --version <tag>       Install a specific release tag (e.g. v1.2.6). Default: latest release.
  --mirror <url>        GitHub download proxy prefix (e.g. https://gh-proxy.com/).
  --install-dir <dir>   Directory for extracted binary, docs, and GBCPlugin JAR.
                        Default: /opt/gbcserver (root) or $HOME/.local/share/gbcserver (user).
  --bin-dir <dir>       Directory for the gbcserver symlink.
                        Default: /usr/local/bin (root) or $HOME/.local/bin (user).
  --data-dir <dir>      Custom runtime data directory (passed to httpport/start/systemd).
  --port <port>         Set HTTP port after install (runs: gbcserver httpport <port>).
  --start               Start gbcserver in the background after install.
  --systemd             (Linux root only) Install and start system service gbcserver.service.
  --autostart           Install current-user autostart (runs: gbcserver install-autostart).
  --uninstall           Stop and remove gbcserver binary, symlink, and systemd unit.
  --purge               With --uninstall, also delete the data directory.
  --skip-checksum       Skip SHA-256 verification against SHA256SUMS.txt (only for legacy releases).
  -h, --help            Show this help message.

Environment variables:
  GBC_REPO, GBC_VERSION, GBC_MIRROR, GBC_INSTALL_DIR, GBC_BIN_DIR, GBC_DATA_DIR,
  GBC_HTTP_PORT, GBC_START=1, GBC_SYSTEMD=1, GBC_AUTOSTART=1, GBC_SKIP_CHECKSUM=1,
  GBC_NONINTERACTIVE=1, GBC_LANG
EOF
    fi
}

parse_args() {
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -i|--interactive)
                FORCE_INTERACTIVE=1
                NON_INTERACTIVE=0
                shift
                ;;
            -y|--yes|--non-interactive)
                NON_INTERACTIVE=1
                FORCE_INTERACTIVE=0
                shift
                ;;
            --lang)
                [ "$#" -ge 2 ] || die "$(t '--lang 需要指定语言值（zh 或 en）' '--lang requires a value (zh or en)')"
                UI_LANG="$2"
                detect_lang
                shift 2
                ;;
            --lang=*)
                UI_LANG="${1#*=}"
                detect_lang
                shift
                ;;
            --version)
                [ "$#" -ge 2 ] || die "$(t '--version 需要指定版本号' '--version requires a value')"
                VERSION="$2"
                shift 2
                ;;
            --version=*)
                VERSION="${1#*=}"
                shift
                ;;
            --mirror)
                [ "$#" -ge 2 ] || die "$(t '--mirror 需要指定代理地址' '--mirror requires a value')"
                MIRROR="$2"
                shift 2
                ;;
            --mirror=*)
                MIRROR="${1#*=}"
                shift
                ;;
            --install-dir)
                [ "$#" -ge 2 ] || die "$(t '--install-dir 需要指定目录路径' '--install-dir requires a value')"
                INSTALL_DIR="$2"
                shift 2
                ;;
            --install-dir=*)
                INSTALL_DIR="${1#*=}"
                shift
                ;;
            --bin-dir)
                [ "$#" -ge 2 ] || die "$(t '--bin-dir 需要指定目录路径' '--bin-dir requires a value')"
                BIN_DIR="$2"
                shift 2
                ;;
            --bin-dir=*)
                BIN_DIR="${1#*=}"
                shift
                ;;
            --data-dir)
                [ "$#" -ge 2 ] || die "$(t '--data-dir 需要指定目录路径' '--data-dir requires a value')"
                DATA_DIR="$2"
                shift 2
                ;;
            --data-dir=*)
                DATA_DIR="${1#*=}"
                shift
                ;;
            --port)
                [ "$#" -ge 2 ] || die "$(t '--port 需要指定端口号' '--port requires a value')"
                HTTP_PORT="$2"
                shift 2
                ;;
            --port=*)
                HTTP_PORT="${1#*=}"
                shift
                ;;
            --start)
                DO_START=1
                shift
                ;;
            --systemd)
                DO_SYSTEMD=1
                shift
                ;;
            --autostart)
                DO_AUTOSTART=1
                shift
                ;;
            --uninstall)
                DO_UNINSTALL=1
                shift
                ;;
            --skip-checksum)
                SKIP_CHECKSUM=1
                shift
                ;;
            --purge)
                DO_PURGE=1
                shift
                ;;
            -h|--help)
                SHOW_HELP=1
                shift
                ;;
            *)
                die "$(t "未知选项：$1（请使用 --help 查看用法）" "Unknown option: $1 (use --help for usage)")"
                ;;
        esac
    done
}

has_cmd() {
    command -v "$1" >/dev/null 2>&1
}

is_root() {
    [ "$(id -u)" -eq 0 ]
}

can_interact() {
    ( : </dev/tty ) >/dev/null 2>&1
}

is_valid_port() {
    case "$1" in
        ''|*[!0-9]*) return 1 ;;
    esac
    [ "$1" -ge 1 ] && [ "$1" -le 65535 ]
}

tty_print() {
    printf '%s\n' "$*" >/dev/tty
}

prompt_input() {
    _p_msg="$1"
    _p_def="$2"
    if [ -n "$_p_def" ]; then
        printf '%s [%s]: ' "$_p_msg" "$_p_def" >/dev/tty
    else
        printf '%s: ' "$_p_msg" >/dev/tty
    fi
    if ! IFS= read -r _p_val </dev/tty; then
        _p_val=""
    fi
    if [ -z "$_p_val" ]; then
        PROMPT_RESULT="$_p_def"
    else
        PROMPT_RESULT="$_p_val"
    fi
}

prompt_confirm() {
    _c_msg="$1"
    _c_def="$2"
    if [ "$_c_def" = "y" ]; then
        _c_hint="Y/n"
    else
        _c_hint="y/N"
    fi
    while :; do
        printf '%s [%s]: ' "$_c_msg" "$_c_hint" >/dev/tty
        if ! IFS= read -r _c_val </dev/tty; then
            _c_val=""
        fi
        case "$_c_val" in
            '')
                [ "$_c_def" = "y" ] && return 0 || return 1
                ;;
            y|Y|yes|YES|是)
                return 0
                ;;
            n|N|no|NO|否)
                return 1
                ;;
            *)
                tty_print "$(t '请输入 y 或 n。' 'Please enter y or n.')"
                ;;
        esac
    done
}

set_default_paths() {
    if is_root; then
        [ -n "$INSTALL_DIR" ] || INSTALL_DIR="/opt/gbcserver"
        [ -n "$BIN_DIR" ] || BIN_DIR="/usr/local/bin"
    else
        [ -n "$INSTALL_DIR" ] || INSTALL_DIR="${HOME}/.local/share/gbcserver"
        [ -n "$BIN_DIR" ] || BIN_DIR="${HOME}/.local/bin"
    fi
}

detect_target() {
    OS_RAW="$(uname -s 2>/dev/null || printf 'unknown')"
    ARCH_RAW="$(uname -m 2>/dev/null || printf 'unknown')"

    case "$OS_RAW" in
        Linux)
            case "$ARCH_RAW" in
                x86_64|amd64)            TARGET="linux-amd64" ;;
                i386|i486|i586|i686|x86) TARGET="linux-386" ;;
                aarch64|arm64)           TARGET="linux-arm64-aarch64" ;;
                armv7*|armv7l)           TARGET="linux-armv7" ;;
                armv6*|armv6l)           TARGET="linux-armv6" ;;
                armv5*|arm|armel)        TARGET="linux-armv5" ;;
                loongarch64|loong64)     TARGET="linux-loong64" ;;
                ppc64le|powerpc64le)     TARGET="linux-ppc64le" ;;
                riscv64)                 TARGET="linux-riscv64" ;;
                s390x)                   TARGET="linux-s390x" ;;
                *) die "$(t "不支持的 Linux 架构：${ARCH_RAW}" "Unsupported Linux architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        Darwin)
            case "$ARCH_RAW" in
                x86_64|amd64)  TARGET="darwin-amd64" ;;
                arm64|aarch64) TARGET="darwin-arm64" ;;
                *) die "$(t "不支持的 macOS 架构：${ARCH_RAW}" "Unsupported macOS architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        FreeBSD)
            case "$ARCH_RAW" in
                amd64|x86_64)  TARGET="freebsd-amd64" ;;
                i386|i686|386) TARGET="freebsd-386" ;;
                arm64|aarch64) TARGET="freebsd-arm64" ;;
                arm*)          TARGET="freebsd-arm" ;;
                *) die "$(t "不支持的 FreeBSD 架构：${ARCH_RAW}" "Unsupported FreeBSD architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        OpenBSD)
            case "$ARCH_RAW" in
                amd64|x86_64)  TARGET="openbsd-amd64" ;;
                arm64|aarch64) TARGET="openbsd-arm64" ;;
                *) die "$(t "不支持的 OpenBSD 架构：${ARCH_RAW}" "Unsupported OpenBSD architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        NetBSD)
            case "$ARCH_RAW" in
                amd64|x86_64) TARGET="netbsd-amd64" ;;
                *) die "$(t "不支持的 NetBSD 架构：${ARCH_RAW}" "Unsupported NetBSD architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        SunOS)
            case "$ARCH_RAW" in
                i86pc|amd64|x86_64) TARGET="illumos-amd64" ;;
                *) die "$(t "不支持的 illumos 架构：${ARCH_RAW}" "Unsupported illumos architecture: ${ARCH_RAW}")" ;;
            esac
            ;;
        *)
            die "$(t "不支持的操作系统：${OS_RAW}（Windows 请使用 install.ps1）" "Unsupported OS: ${OS_RAW} (on Windows, please use install.ps1)")"
            ;;
    esac
}

run_interactive_wizard() {
    tty_print ""
    tty_print "========================================"
    tty_print "  $(t 'GBC Server 交互式安装向导' 'GBC Server Interactive Installer')"
    tty_print "========================================"
    tty_print "$(t '检测到目标平台：' 'Detected platform: ')${TARGET} (${OS_RAW}/${ARCH_RAW})"
    tty_print ""

    # If already installed, offer Upgrade / Uninstall / Cancel.
    if [ -x "${INSTALL_DIR}/gbcserver" ] || [ -f /etc/systemd/system/gbcserver.service ]; then
        tty_print "$(t '检测到已有安装：' 'Existing installation detected: ')${INSTALL_DIR}"
        tty_print "  1) $(t '升级 / 重新安装（保留运行数据）' 'Upgrade / Reinstall (preserves runtime data)')"
        tty_print "  2) $(t '卸载 GBC Server' 'Uninstall GBC Server')"
        tty_print "  3) $(t '取消退出' 'Cancel')"
        while :; do
            prompt_input "$(t '请选择操作' 'Choose an action')" "1"
            case "$PROMPT_RESULT" in
                1)
                    DO_UNINSTALL=0
                    break
                    ;;
                2)
                    DO_UNINSTALL=1
                    if prompt_confirm "$(t '是否同时删除运行数据目录（包含数据库与备份）？' 'Also delete runtime data directory (database & backups)?')" "n"; then
                        DO_PURGE=1
                    else
                        DO_PURGE=0
                    fi
                    if ! prompt_confirm "$(t '确认执行卸载？' 'Proceed with uninstall?')" "n"; then
                        tty_print "$(t '已取消。' 'Cancelled.')"
                        exit 0
                    fi
                    return
                    ;;
                3)
                    tty_print "$(t '已取消。' 'Cancelled.')"
                    exit 0
                    ;;
                *)
                    tty_print "$(t '请输入 1、2 或 3。' 'Please enter 1, 2, or 3.')"
                    ;;
            esac
        done
        tty_print ""
    fi

    # 1. Release version
    _def_ver="${VERSION:-latest}"
    prompt_input "$(t '安装版本（留空或输入 latest 获取最新正式版，例如 v1.2.6）' 'Release version (latest or tag like v1.2.6)')" "$_def_ver"
    if [ "$PROMPT_RESULT" = "latest" ]; then
        VERSION=""
    else
        VERSION="$PROMPT_RESULT"
    fi

    # 2. Mirror / download proxy
    _def_mirror="${MIRROR:-none}"
    prompt_input "$(t 'GitHub 下载代理前缀（直连请保持 none，例如 https://gh-proxy.com/）' 'GitHub mirror prefix (keep none for direct, e.g. https://gh-proxy.com/)')" "$_def_mirror"
    if [ "$PROMPT_RESULT" = "none" ]; then
        MIRROR=""
    else
        MIRROR="$PROMPT_RESULT"
    fi

    # 3. Install directory & bin symlink directory
    prompt_input "$(t '程序安装目录（存放主程序、文档与 GBCPlugin 插件）' 'Install directory (binary, docs, and GBCPlugin)')" "$INSTALL_DIR"
    INSTALL_DIR="$PROMPT_RESULT"

    prompt_input "$(t '命令软链接目录（加入 PATH 的 bin 目录）' 'Symlink bin directory (in PATH)')" "$BIN_DIR"
    BIN_DIR="$PROMPT_RESULT"

    # 4. Startup / service mode
    tty_print ""
    tty_print "$(t '请选择安装后的启动与服务方式：' 'Choose startup / service mode:')"
    if [ "$OS_RAW" = "Linux" ] && is_root && has_cmd systemctl; then
        _def_mode="1"
        if [ "$DO_START" -eq 1 ] && [ "$DO_SYSTEMD" -eq 0 ]; then _def_mode="2"; fi
        tty_print "  1) $(t '安装为 systemd 系统服务并立即启动（推荐）' 'Install & start systemd service gbcserver.service (recommended)')"
        tty_print "  2) $(t '仅立即后台启动（gbcserver start --background）' 'Start in background now (gbcserver start --background)')"
        tty_print "  3) $(t '仅安装程序，稍后手动启动' 'Install only (start manually later)')"
        while :; do
            prompt_input "$(t '请选择' 'Select option')" "$_def_mode"
            case "$PROMPT_RESULT" in
                1) DO_SYSTEMD=1; DO_START=0; DO_AUTOSTART=0; break ;;
                2) DO_SYSTEMD=0; DO_START=1; DO_AUTOSTART=0; break ;;
                3) DO_SYSTEMD=0; DO_START=0; DO_AUTOSTART=0; break ;;
                *) tty_print "$(t '请输入 1、2 或 3。' 'Please enter 1, 2, or 3.')" ;;
            esac
        done
    elif [ "$OS_RAW" = "Linux" ]; then
        _def_mode="1"
        if [ "$DO_AUTOSTART" -eq 1 ]; then _def_mode="2"; fi
        tty_print "  1) $(t '立即后台启动（gbcserver start --background）' 'Start in background now (gbcserver start --background)')"
        tty_print "  2) $(t '配置当前用户开机自启并立即后台启动' 'Enable user autostart and start in background')"
        tty_print "  3) $(t '仅安装程序，稍后手动启动' 'Install only (start manually later)')"
        while :; do
            prompt_input "$(t '请选择' 'Select option')" "$_def_mode"
            case "$PROMPT_RESULT" in
                1) DO_SYSTEMD=0; DO_START=1; DO_AUTOSTART=0; break ;;
                2) DO_SYSTEMD=0; DO_START=1; DO_AUTOSTART=1; break ;;
                3) DO_SYSTEMD=0; DO_START=0; DO_AUTOSTART=0; break ;;
                *) tty_print "$(t '请输入 1、2 或 3。' 'Please enter 1, 2, or 3.')" ;;
            esac
        done
    else
        tty_print "  1) $(t '立即后台启动（gbcserver start --background）' 'Start in background now (gbcserver start --background)')"
        tty_print "  2) $(t '仅安装程序，稍后手动启动' 'Install only (start manually later)')"
        while :; do
            prompt_input "$(t '请选择' 'Select option')" "1"
            case "$PROMPT_RESULT" in
                1) DO_SYSTEMD=0; DO_START=1; DO_AUTOSTART=0; break ;;
                2) DO_SYSTEMD=0; DO_START=0; DO_AUTOSTART=0; break ;;
                *) tty_print "$(t '请输入 1 或 2。' 'Please enter 1 or 2.')" ;;
            esac
        done
    fi

    # 5. Runtime data directory
    if [ -n "$DATA_DIR" ]; then
        _def_data="$DATA_DIR"
    elif [ "$DO_SYSTEMD" -eq 1 ]; then
        _def_data="/var/lib/gbcserver"
    elif [ "$OS_RAW" = "Linux" ]; then
        _def_data="${HOME}/gbcserver"
    else
        _def_data="${INSTALL_DIR}/gbcserver"
    fi
    prompt_input "$(t '运行数据目录（存放 SQLite 数据库、备份与上传文件）' 'Runtime data directory (SQLite DB, backups, uploads)')" "$_def_data"
    DATA_DIR="$PROMPT_RESULT"

    # 6. Optional HTTP port
    _def_port="${HTTP_PORT:-default}"
    while :; do
        prompt_input "$(t 'HTTP 监听端口（保持 default 不修改，或输入 1-65535，如 8080）' 'HTTP port (keep default unchanged, or enter 1-65535 e.g. 8080)')" "$_def_port"
        if [ "$PROMPT_RESULT" = "default" ]; then
            HTTP_PORT=""
            break
        elif is_valid_port "$PROMPT_RESULT"; then
            HTTP_PORT="$PROMPT_RESULT"
            break
        else
            tty_print "$(t '端口无效，请输入 1-65535 之间的数字或输入 default。' 'Invalid port. Enter a number between 1 and 65535, or default.')"
        fi
    done

    # 7. Confirmation summary
    tty_print ""
    tty_print "----------------------------------------"
    tty_print "$(t '请确认安装配置：' 'Installation Summary:')"
    tty_print "  $(t '目标平台：' 'Target:      ')${TARGET}"
    tty_print "  $(t '安装版本：' 'Version:     ')${VERSION:-latest}"
    tty_print "  $(t '下载代理：' 'Mirror:      ')${MIRROR:-none}"
    tty_print "  $(t '安装目录：' 'Install dir: ')${INSTALL_DIR}"
    tty_print "  $(t '命令链接：' 'Bin dir:     ')${BIN_DIR}"
    tty_print "  $(t '数据目录：' 'Data dir:    ')${DATA_DIR}"
    tty_print "  $(t 'HTTP 端口：' 'HTTP port:   ')${HTTP_PORT:-$(t '保持默认' 'default (unchanged)')}"
    if [ "$DO_SYSTEMD" -eq 1 ]; then
        _mode_label="$(t 'systemd 系统服务并启动' 'systemd service (enabled & started)')"
    elif [ "$DO_AUTOSTART" -eq 1 ] && [ "$DO_START" -eq 1 ]; then
        _mode_label="$(t '用户开机自启 + 后台启动' 'user autostart + background start')"
    elif [ "$DO_START" -eq 1 ]; then
        _mode_label="$(t '立即后台启动' 'background start')"
    else
        _mode_label="$(t '仅安装，不启动' 'install only')"
    fi
    tty_print "  $(t '启动方式：' 'Startup:     ')${_mode_label}"
    tty_print "----------------------------------------"

    if ! prompt_confirm "$(t '确认开始安装？' 'Proceed with installation?')" "y"; then
        tty_print "$(t '已取消安装。' 'Installation cancelled.')"
        exit 0
    fi
    tty_print ""
}

http_get_text() {
    url="$1"
    if has_cmd curl; then
        curl -fsSL --connect-timeout 15 --retry 2 -H "Accept: application/vnd.github+json" "$url"
    elif has_cmd wget; then
        wget -qO- --timeout=15 --tries=3 --header="Accept: application/vnd.github+json" "$url"
    else
        die "$(t '未找到 curl 或 wget，请先安装其中一个工具后重试。' 'Neither curl nor wget was found. Please install curl or wget and retry.')"
    fi
}

http_download() {
    url="$1"
    dest="$2"
    if has_cmd curl; then
        curl -fL --connect-timeout 20 --retry 3 --progress-bar -o "$dest" "$url"
    elif has_cmd wget; then
        wget --timeout=20 --tries=3 -O "$dest" "$url"
    else
        die "$(t '未找到 curl 或 wget，请先安装其中一个工具后重试。' 'Neither curl nor wget was found. Please install curl or wget and retry.')"
    fi
}

apply_mirror() {
    raw_url="$1"
    if [ -z "$MIRROR" ]; then
        printf '%s' "$raw_url"
        return
    fi
    case "$MIRROR" in
        */) printf '%s%s' "$MIRROR" "$raw_url" ;;
        *)  printf '%s/%s' "$MIRROR" "$raw_url" ;;
    esac
}

resolve_version() {
    if [ -n "$VERSION" ]; then
        case "$VERSION" in
            v*) ;;
            *)  VERSION="v$VERSION" ;;
        esac
        return
    fi

    log_info "$(t "正在从 GitHub (${REPO}) 查询最新版本..." "Querying latest release from GitHub (${REPO})...")"
    api_url="https://api.github.com/repos/${REPO}/releases/latest"
    tag=""
    if json="$(http_get_text "$api_url" 2>/dev/null || true)"; then
        tag="$(printf '%s' "$json" | tr '\r\n' '  ' | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')"
    fi

    # Fallback: resolve /releases/latest HTTP redirect if GitHub API is rate-limited.
    if [ -z "$tag" ] && has_cmd curl; then
        latest_url="$(apply_mirror "https://github.com/${REPO}/releases/latest")"
        effective="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$latest_url" 2>/dev/null || true)"
        case "$effective" in
            */releases/tag/*)
                tag="${effective##*/releases/tag/}"
                tag="${tag%%\?*}"
                ;;
        esac
    fi

    [ -n "$tag" ] || die "$(t '无法确定最新发布版本，请显式传入 --version vX.Y.Z。' 'Failed to determine latest release tag. Pass --version vX.Y.Z explicitly.')"
    VERSION="$tag"
}

compute_sha256() {
    file_path="$1"
    if has_cmd sha256sum; then
        sha256sum "$file_path" | awk '{print tolower($1)}'
    elif has_cmd shasum; then
        shasum -a 256 "$file_path" | awk '{print tolower($1)}'
    elif has_cmd openssl; then
        openssl dgst -sha256 "$file_path" | awk '{print tolower($NF)}'
    elif has_cmd python3; then
        python3 -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest().lower())' "$file_path"
    else
        die "$(t '未找到 SHA-256 校验工具（需要 sha256sum、shasum、openssl 或 python3）。' 'No SHA-256 tool found (sha256sum, shasum, openssl, or python3).')"
    fi
}

verify_archive_checksum() {
    zip_file="$1"
    asset_name="$2"
    sums_url="$3"
    if [ "$SKIP_CHECKSUM" -eq 1 ]; then
        log_warn "$(t '已按参数跳过 SHA-256 校验（--skip-checksum）。' 'Skipping SHA-256 verification (--skip-checksum).')"
        return 0
    fi
    sums_path="${TMP_DIR}/SHA256SUMS.txt"
    log_info "$(t '正在下载并校验 SHA256SUMS.txt ...' 'Downloading and verifying SHA256SUMS.txt ...')"
    if ! http_download "$sums_url" "$sums_path" 2>/dev/null; then
        die "$(t '下载 SHA256SUMS.txt 失败（如安装旧版无校验清单的发行版，请显式传入 --skip-checksum）。' 'Failed to download SHA256SUMS.txt (pass --skip-checksum explicitly only for legacy releases without checksums).')"
    fi
    expected="$(awk -v name="$asset_name" '{f=$2; sub(/^\*/, "", f); if (f == name) {print tolower($1); exit}}' "$sums_path")"
    [ -n "$expected" ] || die "$(t "SHA256SUMS.txt 中未找到 ${asset_name} 的校验记录。" "No checksum entry found for ${asset_name} in SHA256SUMS.txt.")"
    actual="$(compute_sha256 "$zip_file")"
    if [ "$actual" != "$expected" ]; then
        die "$(t "SHA-256 校验失败：期望 ${expected}，实际 ${actual}" "SHA-256 mismatch: expected ${expected}, got ${actual}")"
    fi
    log_info "$(t "SHA-256 校验通过：${actual}" "SHA-256 verified: ${actual}")"
}

extract_zip() {
    zip_file="$1"
    dest_dir="$2"
    if has_cmd unzip; then
        unzip -q -o "$zip_file" -d "$dest_dir"
    elif has_cmd bsdtar; then
        bsdtar -xf "$zip_file" -C "$dest_dir"
    elif has_cmd python3; then
        python3 -m zipfile -e "$zip_file" "$dest_dir"
    else
        die "$(t '未找到 ZIP 解压工具（需要 unzip、bsdtar 或 python3）。' 'No zip extractor found (need unzip, bsdtar, or python3).')"
    fi
}

stop_existing_service() {
    WAS_SYSTEMD_ACTIVE=0
    if is_root && has_cmd systemctl && [ -f /etc/systemd/system/gbcserver.service ]; then
        if systemctl is-active --quiet gbcserver.service 2>/dev/null; then
            log_info "$(t '正在停止运行中的 systemd 服务 gbcserver.service...' 'Stopping running systemd service gbcserver.service...')"
            systemctl stop gbcserver.service
            WAS_SYSTEMD_ACTIVE=1
        fi
    fi

    if [ -x "$INSTALL_DIR/gbcserver" ]; then
        if [ -n "$DATA_DIR" ]; then
            "$INSTALL_DIR/gbcserver" stop --data-dir "$DATA_DIR" >/dev/null 2>&1 || true
        else
            "$INSTALL_DIR/gbcserver" stop >/dev/null 2>&1 || true
        fi
    fi
}

install_systemd_service() {
    [ "$OS_RAW" = "Linux" ] || die "$(t '--systemd 仅支持 Linux 系统。' '--systemd is only supported on Linux.')"
    is_root || die "$(t '--systemd 需要 root 权限（请使用 sudo 运行）。' '--systemd requires root privileges (run with sudo).')"
    has_cmd systemctl || die "$(t '未找到 systemctl。' 'systemctl not found.')"

    svc_data_dir="${DATA_DIR:-/var/lib/gbcserver}"
    if ! id "$SERVICE_USER" >/dev/null 2>&1; then
        log_info "$(t "正在创建系统用户 '${SERVICE_USER}'..." "Creating system user '${SERVICE_USER}'...")"
        if has_cmd useradd; then
            useradd --system --home-dir "$svc_data_dir" --shell /usr/sbin/nologin "$SERVICE_USER" 2>/dev/null \
                || useradd -r -d "$svc_data_dir" -s /sbin/nologin "$SERVICE_USER"
        elif has_cmd adduser; then
            adduser -S -D -H -h "$svc_data_dir" "$SERVICE_USER"
        else
            die "$(t "无法创建系统用户 '${SERVICE_USER}'：未找到 useradd 或 adduser。" "Cannot create system user '${SERVICE_USER}': useradd/adduser not found.")"
        fi
    fi

    mkdir -p "$svc_data_dir"
    chown -R "${SERVICE_USER}:${SERVICE_USER}" "$svc_data_dir"
    chmod 700 "$svc_data_dir"

    unit_path="/etc/systemd/system/gbcserver.service"
    cat > "$unit_path" <<EOF
[Unit]
Description=GBC Server unified Web API and plugin listeners
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
WorkingDirectory=${svc_data_dir}
ExecStart=${INSTALL_DIR}/gbcserver start --data-dir ${svc_data_dir}
Restart=on-failure
RestartSec=3
TimeoutStopSec=15
UMask=0077
NoNewPrivileges=true
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=${svc_data_dir}

[Install]
WantedBy=multi-user.target
EOF

    systemctl daemon-reload
    systemctl enable --now gbcserver.service
    log_info "$(t "已安装并启动 systemd 服务：gbcserver.service（数据目录：${svc_data_dir}）" "systemd service installed and started: gbcserver.service (data dir: ${svc_data_dir})")"
}

do_uninstall() {
    set_default_paths
    stop_existing_service

    if is_root && has_cmd systemctl && [ -f /etc/systemd/system/gbcserver.service ]; then
        systemctl disable gbcserver.service >/dev/null 2>&1 || true
        rm -f /etc/systemd/system/gbcserver.service
        systemctl daemon-reload >/dev/null 2>&1 || true
        log_info "$(t '已移除 /etc/systemd/system/gbcserver.service' 'Removed /etc/systemd/system/gbcserver.service')"
    fi

    if [ -x "$INSTALL_DIR/gbcserver" ]; then
        "$INSTALL_DIR/gbcserver" uninstall-autostart >/dev/null 2>&1 || true
    fi

    if [ -L "$BIN_DIR/gbcserver" ] || [ -f "$BIN_DIR/gbcserver" ]; then
        rm -f "$BIN_DIR/gbcserver"
        log_info "$(t "已移除 $BIN_DIR/gbcserver" "Removed $BIN_DIR/gbcserver")"
    fi

    if [ -d "$INSTALL_DIR" ]; then
        rm -rf "$INSTALL_DIR"
        log_info "$(t "已移除 $INSTALL_DIR" "Removed $INSTALL_DIR")"
    fi

    if [ "$DO_PURGE" -eq 1 ]; then
        purge_dir="$DATA_DIR"
        if [ -z "$purge_dir" ]; then
            if is_root && [ -d /var/lib/gbcserver ]; then
                purge_dir="/var/lib/gbcserver"
            elif [ -d "${HOME}/gbcserver" ]; then
                purge_dir="${HOME}/gbcserver"
            fi
        fi
        if [ -n "$purge_dir" ] && [ -d "$purge_dir" ]; then
            rm -rf "$purge_dir"
            log_info "$(t "已清除数据目录：$purge_dir" "Purged data directory: $purge_dir")"
        fi
    else
        log_info "$(t '已保留运行数据目录（如需彻底删除请附加 --purge）。' 'Runtime data directory was preserved (pass --purge to remove it as well).')"
    fi

    log_info "$(t '卸载完成。' 'Uninstall complete.')"
}

main() {
    detect_lang
    parse_args "$@"
    detect_lang

    if [ "$SHOW_HELP" -eq 1 ]; then
        print_help
        exit 0
    fi

    set_default_paths

    if [ "$DO_UNINSTALL" -eq 1 ]; then
        do_uninstall
        exit 0
    fi

    detect_target

    if [ "$FORCE_INTERACTIVE" -eq 1 ]; then
        can_interact || die "$(t '已指定交互模式，但当前没有可用 TTY（/dev/tty）。' 'Interactive mode requested, but no TTY (/dev/tty) is available.')"
        run_interactive_wizard
    elif [ "$NON_INTERACTIVE" -eq 0 ] && [ "${CI:-}" != "true" ] && can_interact; then
        run_interactive_wizard
    fi

    if [ "$DO_UNINSTALL" -eq 1 ]; then
        do_uninstall
        exit 0
    fi

    if [ -n "$HTTP_PORT" ] && ! is_valid_port "$HTTP_PORT"; then
        die "$(t "无效的 HTTP 端口：${HTTP_PORT}（必须在 1-65535 之间）" "Invalid HTTP port: ${HTTP_PORT} (must be 1-65535)")"
    fi

    resolve_version

    asset_name="gbcserver-${TARGET}.zip"
    raw_url="https://github.com/${REPO}/releases/download/${VERSION}/${asset_name}"
    download_url="$(apply_mirror "$raw_url")"

    TMP_DIR="$(mktemp -d 2>/dev/null || mktemp -d -t gbcserver-install)"
    zip_path="${TMP_DIR}/${asset_name}"
    extract_dir="${TMP_DIR}/extracted"
    mkdir -p "$extract_dir"

    log_info "$(t '目标平台：' 'Target:  ')${TARGET}"
    log_info "$(t '安装版本：' 'Version: ')${VERSION}"
    log_info "$(t '正在下载：' 'Downloading ')${download_url} ..."
    http_download "$download_url" "$zip_path"

    sums_raw_url="https://github.com/${REPO}/releases/download/${VERSION}/SHA256SUMS.txt"
    sums_url="$(apply_mirror "$sums_raw_url")"
    verify_archive_checksum "$zip_path" "$asset_name" "$sums_url"

    log_info "$(t '正在解压安装包...' 'Extracting package...')"
    extract_zip "$zip_path" "$extract_dir"
    [ -f "${extract_dir}/gbcserver" ] || die "$(t '安装包中缺少 gbcserver 主程序文件。' 'Archive is missing the gbcserver binary.')"

    stop_existing_service

    mkdir -p "$INSTALL_DIR" "$BIN_DIR"
    cp -f "${extract_dir}/gbcserver" "${INSTALL_DIR}/gbcserver"
    chmod 755 "${INSTALL_DIR}/gbcserver"

    for doc in "${extract_dir}"/*.md; do
        if [ -f "$doc" ]; then
            cp -f "$doc" "${INSTALL_DIR}/"
        fi
    done

    if [ -d "${extract_dir}/plugins" ]; then
        rm -rf "${INSTALL_DIR}/plugins"
        cp -R "${extract_dir}/plugins" "${INSTALL_DIR}/plugins"
    fi

    ln -sf "${INSTALL_DIR}/gbcserver" "${BIN_DIR}/gbcserver"

    if [ -n "$HTTP_PORT" ]; then
        log_info "$(t "正在设置 HTTP 端口为 ${HTTP_PORT}..." "Setting HTTP port to ${HTTP_PORT}...")"
        if [ -n "$DATA_DIR" ]; then
            mkdir -p "$DATA_DIR"
            "${INSTALL_DIR}/gbcserver" httpport "$HTTP_PORT" --data-dir "$DATA_DIR"
        elif [ "$DO_SYSTEMD" -eq 1 ]; then
            mkdir -p /var/lib/gbcserver
            "${INSTALL_DIR}/gbcserver" httpport "$HTTP_PORT" --data-dir /var/lib/gbcserver
        else
            "${INSTALL_DIR}/gbcserver" httpport "$HTTP_PORT"
        fi
    fi

    if [ "$DO_SYSTEMD" -eq 1 ]; then
        install_systemd_service
    elif [ "${WAS_SYSTEMD_ACTIVE:-0}" -eq 1 ]; then
        log_info "$(t '正在重启原有 systemd 服务 gbcserver.service...' 'Restarting existing systemd service gbcserver.service...')"
        systemctl start gbcserver.service
    else
        if [ "$DO_AUTOSTART" -eq 1 ]; then
            log_info "$(t '正在配置当前用户开机自启...' 'Installing user autostart...')"
            if [ -n "$DATA_DIR" ]; then
                "${INSTALL_DIR}/gbcserver" install-autostart --data-dir "$DATA_DIR"
            else
                "${INSTALL_DIR}/gbcserver" install-autostart
            fi
        fi

        if [ "$DO_START" -eq 1 ]; then
            log_info "$(t '正在后台启动 gbcserver...' 'Starting gbcserver in the background...')"
            if [ -n "$DATA_DIR" ]; then
                "${INSTALL_DIR}/gbcserver" start --background --data-dir "$DATA_DIR"
            else
                "${INSTALL_DIR}/gbcserver" start --background
            fi
        fi
    fi

    log_info "$(t "GBC Server ${VERSION} (${TARGET}) 安装完成！" "Installed GBC Server ${VERSION} (${TARGET})!")"
    log_info "  $(t '主程序：' 'Binary:  ')${INSTALL_DIR}/gbcserver"
    log_info "  $(t '软链接：' 'Symlink: ')${BIN_DIR}/gbcserver"
    if [ -d "${INSTALL_DIR}/plugins/gbc-plugin" ]; then
        log_info "  $(t '游戏插件：' 'Plugin:  ')${INSTALL_DIR}/plugins/gbc-plugin/"
    fi

    case ":${PATH}:" in
        *":${BIN_DIR}:"*) ;;
        *)
            log_warn "$(t "${BIN_DIR} 尚未加入 PATH，可执行以下命令添加：" "${BIN_DIR} is not in your PATH. Add it with:")"
            printf '  export PATH="%s:$PATH"\n' "$BIN_DIR"
            ;;
    esac

    if [ "$DO_START" -eq 0 ] && [ "$DO_SYSTEMD" -eq 0 ] && [ "${WAS_SYSTEMD_ACTIVE:-0}" -eq 0 ]; then
        log_info "$(t '后续步骤：' 'Next steps:')"
        if [ -n "$DATA_DIR" ]; then
            printf '  gbcserver start --background --data-dir "%s"\n' "$DATA_DIR"
        else
            printf '  gbcserver httpport 8080   # %s\n' "$(t '若 80 端口被占用或非 root 可选' 'optional if port 80 is busy or non-root')"
            printf '  gbcserver start --background\n'
        fi
    fi
}

main "$@"
