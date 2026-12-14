package plugin

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// CurrentPluginProtocol 是当前服务端实现的统一插件协议版本。
	CurrentPluginProtocol = 2
	// MinCompatiblePluginProtocol 是当前服务端声明的最低兼容协议版本。
	// 若未来发生破坏性协议变更，只需递增此值即可触发低版本插件的升级提示。
	MinCompatiblePluginProtocol = 2

	HeaderPluginName              = "X-GBC-Plugin-Name"
	HeaderPluginVersion           = "X-GBC-Plugin-Version"
	HeaderPluginProtocol          = "X-GBC-Plugin-Protocol"
	HeaderServerPluginProtocol    = "X-GBC-Server-Plugin-Protocol"
	HeaderServerMinPluginProtocol = "X-GBC-Server-Min-Plugin-Protocol"
	HeaderPluginUpgradeRequired   = "X-GBC-Plugin-Upgrade-Required"
	HeaderPluginUpgradeMessage    = "X-GBC-Plugin-Upgrade-Message"

	versionWarningCooldown = 30 * time.Minute
)

func (h *Handler) effectiveProtocols() (current int, minCompat int) {
	current = h.CurrentProtocol
	if current <= 0 {
		current = CurrentPluginProtocol
	}
	minCompat = h.MinCompatibleProtocol
	if minCompat <= 0 {
		minCompat = MinCompatiblePluginProtocol
	}
	if minCompat > current {
		minCompat = current
	}
	return current, minCompat
}

// inspectPluginVersion 在所有插件接口响应中注入服务端协议版本头；
// 当检测到不兼容版本或无版本头的旧双插件时，仅返回升级提示头并限频打印日志，不阻断请求。
func (h *Handler) inspectPluginVersion(w http.ResponseWriter, r *http.Request) {
	current, minCompat := h.effectiveProtocols()
	w.Header().Set(HeaderServerPluginProtocol, strconv.Itoa(current))
	w.Header().Set(HeaderServerMinPluginProtocol, strconv.Itoa(minCompat))

	rawProto := strings.TrimSpace(r.Header.Get(HeaderPluginProtocol))
	pluginName := sanitizeHeaderValue(r.Header.Get(HeaderPluginName))
	pluginVersion := sanitizeHeaderValue(r.Header.Get(HeaderPluginVersion))

	if rawProto == "" {
		w.Header().Set(HeaderPluginUpgradeRequired, "recommended")
		w.Header().Set(HeaderPluginUpgradeMessage,
			fmt.Sprintf("Legacy plugin protocol detected; please upgrade to unified GBCPlugin (protocol %d).", current))
		h.logVersionWarning("legacy|"+r.URL.Path,
			"[plugin] 检测到未携带版本头的旧版插件请求 (path=%s, remote=%s)，当前按兼容模式放行，建议升级至统一插件 GBCPlugin。",
			r.URL.Path, r.RemoteAddr)
		return
	}

	proto, err := strconv.Atoi(rawProto)
	if err != nil || proto < minCompat {
		w.Header().Set(HeaderPluginUpgradeRequired, "true")
		w.Header().Set(HeaderPluginUpgradeMessage,
			fmt.Sprintf("Plugin protocol %s is incompatible with server minimum %d; please upgrade GBCPlugin.", sanitizeHeaderValue(rawProto), minCompat))
		h.logVersionWarning("low|"+pluginName+"|"+pluginVersion+"|"+rawProto,
			"[plugin] 插件版本不兼容：name=%s version=%s protocol=%s 低于服务端最低兼容协议 %d（当前仅告警放行，请尽快升级插件）。",
			defaultIfEmpty(pluginName, "unknown"), defaultIfEmpty(pluginVersion, "unknown"), sanitizeHeaderValue(rawProto), minCompat)
		return
	}

	if proto > current {
		w.Header().Set(HeaderPluginUpgradeRequired, "true")
		w.Header().Set(HeaderPluginUpgradeMessage,
			fmt.Sprintf("Plugin protocol %d is newer than server protocol %d; please upgrade gbcserver.", proto, current))
		h.logVersionWarning("high|"+pluginName+"|"+pluginVersion+"|"+rawProto,
			"[plugin] 插件协议版本高于服务端：name=%s version=%s protocol=%d > server=%d（当前仅告警放行，建议升级 gbcserver）。",
			defaultIfEmpty(pluginName, "unknown"), defaultIfEmpty(pluginVersion, "unknown"), proto, current)
	}
}

func (h *Handler) logVersionWarning(key, format string, args ...any) {
	now := time.Now()
	h.versionWarnMu.Lock()
	if h.versionWarnedAt == nil {
		h.versionWarnedAt = make(map[string]time.Time)
	}
	if last, ok := h.versionWarnedAt[key]; ok && now.Sub(last) < versionWarningCooldown {
		h.versionWarnMu.Unlock()
		return
	}
	if len(h.versionWarnedAt) >= 256 {
		for k, ts := range h.versionWarnedAt {
			if now.Sub(ts) >= versionWarningCooldown {
				delete(h.versionWarnedAt, k)
			}
		}
	}
	h.versionWarnedAt[key] = now
	h.versionWarnMu.Unlock()
	log.Printf(format, args...)
}

func sanitizeHeaderValue(value string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", ""))
	if len(cleaned) > 64 {
		return cleaned[:64]
	}
	return cleaned
}

func defaultIfEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
