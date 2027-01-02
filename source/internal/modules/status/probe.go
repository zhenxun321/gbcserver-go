package status

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gbcserver/source/internal/store"
	"gbcserver/source/internal/version"
)

const (
	// RecordTypeA 表示常规 A/AAAA 域名或 IP 直连线路。
	RecordTypeA = "a"
	// RecordTypeSRV 表示通过 DNS SRV (_minecraft._tcp.<host>) 动态解析端口的线路。
	RecordTypeSRV = "srv"
	// DefaultProbeWorkers 是单轮批量状态采样时的最大并发探测数。
	DefaultProbeWorkers = 4
)

// APIConfig 描述第三方降级状态探测 API 配置。
type APIConfig struct {
	Name        string
	URLTemplate string
}

// ProbeOptions 描述一次或一轮探测所需的只读运行时配置。
type ProbeOptions struct {
	Timeout                  time.Duration
	APIs                     []APIConfig
	SRVLookup                func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	FallbackTransportFactory func() *http.Transport
}

// ProbeTimeout 计算单线路的探测总超时（允许直连 + 第三方 API 降级链路完整执行）。
func (s *Service) ProbeTimeout(target Target, opts ProbeOptions) time.Duration {
	base := opts.Timeout
	if base <= 0 {
		base = 5 * time.Second
	}
	if target.RecordType != RecordTypeSRV && len(opts.APIs) > 0 {
		return base*2 + time.Second
	}
	return base + time.Second
}

// ProbeTargetSingleflight 合并对同一目标的并发冷启动探测，避免缓存未命中时产生放大。
func (s *Service) ProbeTargetSingleflight(ctx context.Context, target Target, opts ProbeOptions) map[string]any {
	if s == nil {
		return (&Service{}).ProbeTarget(ctx, target, opts)
	}
	return s.DoSingleflight(ctx, target.Key, s.ProbeTimeout(target, opts), func(probeCtx context.Context) map[string]any {
		return s.ProbeTarget(probeCtx, target, opts)
	})
}

// SampleTargets 执行一轮并发有界探测，将结果写入状态样本与缓存、清理过期历史并执行 WAL 被动检查点。
func (s *Service) SampleTargets(ctx context.Context, targets []Target, opts ProbeOptions) ([]Target, bool, time.Time, error) {
	if s == nil || s.db == nil {
		return targets, false, time.Time{}, errors.New("status service 未初始化")
	}
	if len(targets) == 0 {
		return targets, false, s.now(), nil
	}
	updated := make([]Target, len(targets))
	copy(updated, targets)

	results := make([]map[string]any, len(updated))
	workers := DefaultProbeWorkers
	if len(updated) < workers {
		workers = len(updated)
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for index := range updated {
		index := index
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			probeStarted := time.Now()
			probeCtx, cancel := context.WithTimeout(ctx, s.ProbeTimeout(updated[index], opts))
			data := s.ProbeTargetSingleflight(probeCtx, updated[index], opts)
			cancel()
			if data == nil {
				data = probeFailure(errors.New("状态检测失败"))
			}
			if _, ok := data["latencyMs"]; !ok {
				data["latencyMs"] = time.Since(probeStarted).Milliseconds()
			}
			results[index] = data
		}()
	}
	wg.Wait()

	checkedAt := s.now()
	allOffline := true
	for index, target := range updated {
		data := results[index]
		online, _ := data["online"].(bool)
		updated[index].Online = online
		if online {
			allOffline = false
		}
		if resolvedHost, ok := data["resolvedHost"].(string); ok && resolvedHost != "" {
			updated[index].ResolvedHost = resolvedHost
		}
		if resolvedPort, ok := IntValue(data["resolvedPort"]); ok && resolvedPort > 0 {
			updated[index].ResolvedPort = resolvedPort
		}
		if viaSRV, ok := data["resolvedViaSRV"].(bool); ok {
			updated[index].ResolvedViaSRV = viaSRV
		}
		if err := s.PersistSample(ctx, updated[index], data, checkedAt); err != nil {
			return updated, allOffline, checkedAt, err
		}
		s.SetCachedTarget(target.Key, data)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM status_samples WHERE checked_at < ?", checkedAt.Add(-DefaultHistoryWindow).UnixMilli()); err != nil {
		return updated, allOffline, checkedAt, err
	}
	s.InvalidateResponseCache()
	if err := store.CheckpointWAL(ctx, s.db, "PASSIVE"); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("SQLite WAL passive checkpoint 失败: %v", err)
	}
	return updated, allOffline, checkedAt, nil
}

// ResolvedEndpoint 表示单个解析后的探测端点候选。
type ResolvedEndpoint struct {
	Host   string
	Port   int
	ViaSRV bool
}

// ResolveTargetCandidates 解析探测目标的所有候选端点；SRV 线路按 RFC 2782 Priority 升序、Weight 降序排列并去重。
func (s *Service) ResolveTargetCandidates(ctx context.Context, target Target, opts ProbeOptions) ([]ResolvedEndpoint, error) {
	if target.RecordType != RecordTypeSRV {
		return []ResolvedEndpoint{{Host: target.Host, Port: target.Port, ViaSRV: false}}, nil
	}
	fallbackPort := target.Port
	if fallbackPort < 1 || fallbackPort > 65535 {
		fallbackPort = 25565
	}
	lookup := opts.SRVLookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupSRV
	}
	lookupCtx := ctx
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	queryHost := strings.TrimSuffix(strings.TrimSpace(target.Host), ".")
	if strings.HasPrefix(strings.ToLower(queryHost), "_minecraft._tcp.") {
		queryHost = queryHost[len("_minecraft._tcp."):]
	}
	_, records, err := lookup(lookupCtx, "minecraft", "tcp", queryHost)
	if err == nil {
		valid := make([]*net.SRV, 0, len(records))
		for _, record := range records {
			if record == nil {
				continue
			}
			resolvedHost := strings.TrimSuffix(strings.TrimSpace(record.Target), ".")
			resolvedPort := int(record.Port)
			if resolvedHost != "" && resolvedPort >= 1 && resolvedPort <= 65535 {
				valid = append(valid, record)
			}
		}
		if len(valid) > 0 {
			sort.SliceStable(valid, func(i, j int) bool {
				if valid[i].Priority != valid[j].Priority {
					return valid[i].Priority < valid[j].Priority
				}
				return valid[i].Weight > valid[j].Weight
			})
			seen := make(map[string]struct{}, len(valid))
			candidates := make([]ResolvedEndpoint, 0, len(valid))
			for _, record := range valid {
				resolvedHost := strings.TrimSuffix(strings.TrimSpace(record.Target), ".")
				resolvedPort := int(record.Port)
				dedupKey := strings.ToLower(resolvedHost) + ":" + strconv.Itoa(resolvedPort)
				if _, exists := seen[dedupKey]; exists {
					continue
				}
				seen[dedupKey] = struct{}{}
				candidates = append(candidates, ResolvedEndpoint{
					Host:   resolvedHost,
					Port:   resolvedPort,
					ViaSRV: true,
				})
			}
			if len(candidates) > 0 {
				return candidates, nil
			}
		}
		err = errors.New("SRV 记录未返回有效目标主机与端口")
	}
	return []ResolvedEndpoint{{Host: target.Host, Port: fallbackPort, ViaSRV: false}}, err
}

// ResolveTarget 解析探测目标；SRV 线路查询 _minecraft._tcp.<host> 并返回最优候选，A 线路直接返回原主机与端口。
func (s *Service) ResolveTarget(ctx context.Context, target Target, opts ProbeOptions) (string, int, bool, error) {
	candidates, err := s.ResolveTargetCandidates(ctx, target, opts)
	if len(candidates) == 0 {
		return target.Host, target.Port, false, err
	}
	first := candidates[0]
	return first.Host, first.Port, first.ViaSRV, err
}

// ProbeTarget 执行单线路完整探测（含 SRV 多记录优先回退、TCP 直连及 A 线路第三方 API 降级）。
func (s *Service) ProbeTarget(ctx context.Context, target Target, opts ProbeOptions) map[string]any {
	started := time.Now()
	candidates, srvErr := s.ResolveTargetCandidates(ctx, target, opts)
	selected := candidates[0]
	var data map[string]any
	if target.RecordType == RecordTypeSRV {
		handshakeHost := strings.TrimSuffix(strings.TrimSpace(target.Host), ".")
		if strings.HasPrefix(strings.ToLower(handshakeHost), "_minecraft._tcp.") {
			handshakeHost = handshakeHost[len("_minecraft._tcp."):]
		}
		for idx, candidate := range candidates {
			if ctx.Err() != nil && idx > 0 {
				break
			}
			attempt := s.ProbeDirect(ctx, candidate.Host, candidate.Port, handshakeHost, opts.Timeout)
			selected = candidate
			data = attempt
			if online, _ := attempt["online"].(bool); online {
				break
			}
		}
	} else {
		data = s.ProbeResult(ctx, selected.Host, selected.Port, target.Host, false, opts)
	}
	if data != nil {
		if _, exists := data["latencyMs"]; !exists {
			data["latencyMs"] = time.Since(started).Milliseconds()
		}
		data["recordType"] = target.RecordType
		if target.RecordType == RecordTypeSRV {
			data["resolvedHost"] = selected.Host
			data["resolvedPort"] = selected.Port
			data["resolvedViaSRV"] = selected.ViaSRV
			if srvErr != nil {
				if online, _ := data["online"].(bool); !online {
					if existingErr, _ := data["error"].(string); existingErr != "" {
						data["error"] = fmt.Sprintf("SRV 解析失败(%v); 回退检测失败(%s)", srvErr, existingErr)
					} else {
						data["error"] = fmt.Sprintf("SRV 解析失败: %v", srvErr)
					}
				}
			}
		}
	}
	return data
}

// ProbeResult 先尝试 Minecraft TCP 直连，失败时按配置回退到第三方状态 API。
func (s *Service) ProbeResult(ctx context.Context, dialHost string, dialPort int, handshakeHost string, omitPortForSRV bool, opts ProbeOptions) map[string]any {
	direct := s.ProbeDirect(ctx, dialHost, dialPort, handshakeHost, opts.Timeout)
	if direct != nil {
		if online, ok := direct["online"].(bool); ok && online {
			return direct
		}
	}
	if ctx.Err() == nil {
		if fallback := s.ProbeFallback(ctx, dialHost, dialPort, omitPortForSRV, opts); fallback != nil {
			return fallback
		}
	}
	if direct != nil {
		direct["source"] = "none"
		return direct
	}
	return probeFailure(errors.New("状态检测失败"))
}

// ProbeDirect 使用 Minecraft Server List Ping TCP 协议直连探测目标服务器。
func (s *Service) ProbeDirect(ctx context.Context, dialHost string, dialPort int, handshakeHost string, timeout time.Duration) map[string]any {
	if strings.TrimSpace(handshakeHost) == "" {
		handshakeHost = dialHost
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	address := net.JoinHostPort(dialHost, strconv.Itoa(dialPort))
	dialer := net.Dialer{Timeout: timeout}
	dialStarted := time.Now()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	dialLatencyMs := time.Since(dialStarted).Milliseconds()
	if err != nil {
		log.Printf("[STATUS] direct dial %s failed: %v", address, err)
		return map[string]any{"online": false, "players": map[string]int{"online": 0, "max": 0}, "version": "未知", "motd": "", "source": "direct", "error": "服务器连接失败"}
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	_ = conn.SetDeadline(deadline)
	if err := WriteStatusPacket(conn, buildStatusHandshake(handshakeHost, dialPort)); err != nil {
		return probeFailure(err)
	}
	if err := WriteStatusPacket(conn, []byte{0}); err != nil {
		return probeFailure(err)
	}
	frame, err := ReadStatusPacket(conn)
	if err != nil {
		return probeFailure(err)
	}
	reader := bytes.NewReader(frame)
	packetID, err := ReadVarInt(reader)
	if err != nil || packetID != 0 {
		return probeFailure(errors.New("Minecraft status 响应类型无效"))
	}
	jsonLength, err := ReadVarInt(reader)
	if err != nil || jsonLength < 0 || jsonLength > 4*1024*1024 || int64(reader.Len()) < int64(jsonLength) {
		return probeFailure(errors.New("Minecraft status JSON 长度无效"))
	}
	jsonData := make([]byte, jsonLength)
	if _, err := io.ReadFull(reader, jsonData); err != nil {
		return probeFailure(err)
	}
	var payload struct {
		Version struct {
			Name string `json:"name"`
		} `json:"version"`
		Players struct {
			Online int `json:"online"`
			Max    int `json:"max"`
		} `json:"players"`
		Description json.RawMessage `json:"description"`
	}
	if err := json.Unmarshal(jsonData, &payload); err != nil {
		return probeFailure(err)
	}
	latencyMs := dialLatencyMs
	latencyMethod := "tcp_dial"
	if pingRTT, ok := measureMinecraftPingRTT(conn); ok {
		latencyMs = pingRTT
		latencyMethod = "slp_ping"
	}
	return map[string]any{
		"online":        true,
		"players":       map[string]int{"online": payload.Players.Online, "max": payload.Players.Max},
		"version":       payload.Version.Name,
		"motd":          CleanStatusText(MinecraftDescription(payload.Description)),
		"source":        "direct",
		"latencyMs":     latencyMs,
		"latencyMethod": latencyMethod,
	}
}

// measureMinecraftPingRTT 发送 Minecraft SLP 0x01 Ping 数据包并校验 0x01 Pong 回包以测量真实 RTT。
func measureMinecraftPingRTT(conn net.Conn) (int64, bool) {
	var pingPacket [9]byte
	pingPacket[0] = 1
	token := uint64(time.Now().UnixNano())
	binary.BigEndian.PutUint64(pingPacket[1:], token)
	pingStarted := time.Now()
	if err := WriteStatusPacket(conn, pingPacket[:]); err != nil {
		return 0, false
	}
	pongFrame, err := ReadStatusPacket(conn)
	if err != nil {
		return 0, false
	}
	pongReader := bytes.NewReader(pongFrame)
	packetID, err := ReadVarInt(pongReader)
	if err != nil || packetID != 1 || pongReader.Len() != 8 {
		return 0, false
	}
	var echoed [8]byte
	if _, err := io.ReadFull(pongReader, echoed[:]); err != nil {
		return 0, false
	}
	if binary.BigEndian.Uint64(echoed[:]) != token {
		return 0, false
	}
	return time.Since(pingStarted).Milliseconds(), true
}

// ProbeFallback 并发请求第三方状态 API，优先返回首个 online=true 的结果，否则回退首个有效离线响应。
func (s *Service) ProbeFallback(ctx context.Context, host string, port int, omitPortForSRV bool, opts ProbeOptions) map[string]any {
	apis := opts.APIs
	if len(apis) == 0 {
		return nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	fallbackCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	results := make(chan map[string]any, len(apis))
	for _, api := range apis {
		api := api
		go func() {
			data, err := s.fetchStatusAPI(fallbackCtx, api, host, port, omitPortForSRV, opts.FallbackTransportFactory)
			if err != nil {
				log.Printf("[STATUS] fallback API %s (%s:%d) failed: %v", strings.TrimSpace(api.Name), host, port, err)
				data = nil
			}
			select {
			case results <- data:
			case <-fallbackCtx.Done():
			}
		}()
	}
	var offlineFallback map[string]any
	for range apis {
		select {
		case result := <-results:
			if result != nil {
				if online, _ := result["online"].(bool); online {
					return result
				}
				if offlineFallback == nil {
					offlineFallback = result
				}
			}
		case <-fallbackCtx.Done():
			return offlineFallback
		}
	}
	return offlineFallback
}

func (s *Service) fetchStatusAPI(ctx context.Context, api APIConfig, host string, port int, omitPortForSRV bool, transportFactory func() *http.Transport) (map[string]any, error) {
	name := strings.TrimSpace(api.Name)
	if name == "" {
		name = "status-api"
	}
	target, err := ExpandStatusURLWithOptions(api.URLTemplate, host, port, omitPortForSRV)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "gbcserver-go/"+version.Current)
	request.Header.Set("Accept", "application/json")
	started := time.Now()
	var client *http.Client
	if s != nil {
		s.httpMu.RLock()
		client = s.httpClient
		s.httpMu.RUnlock()
	}
	if client == nil {
		var safeTransport *http.Transport
		if transportFactory != nil {
			safeTransport = transportFactory()
		} else {
			safeTransport = newSafeOutboundTransport(false, "已拦截私网或本机状态 API 目标")
		}
		defer safeTransport.CloseIdleConnections()
		client = &http.Client{Transport: safeTransport}
	}
	clientCopy := *client
	clientCopy.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := clientCopy.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%s 返回 HTTP %d", name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 2*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 2*1024*1024 {
		return nil, errors.New("状态 API 响应过大")
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	data, err := ParseStatusAPIResponse(name, payload)
	if err != nil {
		return nil, err
	}
	data["source"] = name
	data["latencyMs"] = time.Since(started).Milliseconds()
	return data, nil
}

// ExpandStatusURLWithOptions 展开第三方状态 API URL 模板。
func ExpandStatusURLWithOptions(template, host string, port int, omitPortForSRV bool) (string, error) {
	template = strings.TrimSpace(template)
	if template == "" {
		return "", errors.New("状态 API URL 为空")
	}
	if !strings.HasPrefix(strings.ToLower(template), "https://") && !strings.HasPrefix(strings.ToLower(template), "http://") {
		return "", errors.New("状态 API URL 必须使用 HTTP 或 HTTPS")
	}
	hostValue := strings.TrimSpace(host)
	if hostValue == "" || port < 1 || port > 65535 {
		return "", errors.New("状态目标地址无效")
	}
	hostPath := url.PathEscape(hostValue)
	hostQuery := url.QueryEscape(hostValue)
	hostPort := hostPath + ":" + strconv.Itoa(port)
	if omitPortForSRV {
		hostPort = hostPath
	} else if strings.Contains(hostValue, ":") {
		hostPort = url.PathEscape(net.JoinHostPort(hostValue, strconv.Itoa(port)))
	}
	return strings.NewReplacer(
		"{hostport}", hostPort,
		"{host}", hostQuery,
		"{port}", strconv.Itoa(port),
	).Replace(template), nil
}

// ParseStatusAPIResponse 解析主流第三方 Minecraft 状态 API 返回的 JSON。
func ParseStatusAPIResponse(name string, payload map[string]any) (map[string]any, error) {
	if payload == nil {
		return nil, errors.New("状态 API 返回空对象")
	}
	if statusAPITruthy(payload["error"]) && strings.Contains(strings.ToLower(name), "minetools") {
		errorText := statusAPIErrorText(payload)
		if errorText == "" {
			errorText = "状态 API 返回错误"
		}
		return nil, errors.New(errorText)
	}
	online, hasOnline := payload["online"].(bool)
	if !hasOnline {
		online = strings.Contains(strings.ToLower(name), "minetools") && payload["error"] == nil
	}
	players := map[string]int{"online": 0, "max": 0}
	if value, ok := payload["players"].(map[string]any); ok {
		players["online"] = statusNumber(value["online"])
		if players["online"] == 0 {
			players["online"] = statusNumber(value["now"])
		}
		players["max"] = statusNumber(value["max"])
	} else {
		players["online"] = statusNumber(payload["players"])
	}
	ver := statusVersionText(payload["version"])
	if value, ok := payload["server"].(map[string]any); ok && ver == "" {
		ver = statusText(value["name"])
	}
	motd := statusText(payload["motd"])
	if motd == "" {
		motd = statusText(payload["description"])
	}
	data := map[string]any{
		"online":  online,
		"players": players,
		"version": CleanStatusText(ver),
		"motd":    CleanStatusText(motd),
	}
	if !online {
		errorText := statusAPIErrorText(payload)
		if errorText != "" {
			data["error"] = errorText
		}
	}
	if data["version"] == "" {
		data["version"] = "未知"
	}
	return data, nil
}

// FormatTargetLabel 格式化单线路在告警消息中的可读标签。
func FormatTargetLabel(target Target) string {
	prefix := ""
	if serverID := strings.TrimSpace(target.ServerID); serverID != "" {
		prefix = "[" + serverID + "] "
	}
	if target.RecordType == RecordTypeSRV {
		if target.ResolvedViaSRV && target.ResolvedHost != "" && target.ResolvedPort > 0 {
			return fmt.Sprintf("%s%s (%s [SRV -> %s])", prefix, target.Name, target.Host, net.JoinHostPort(target.ResolvedHost, strconv.Itoa(target.ResolvedPort)))
		}
		return fmt.Sprintf("%s%s (%s [SRV])", prefix, target.Name, target.Host)
	}
	return fmt.Sprintf("%s%s (%s)", prefix, target.Name, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)))
}

func statusAPITruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return true
	}
}

func statusVersionText(value any) string {
	if object, ok := value.(map[string]any); ok {
		if text := statusText(object); text != "" {
			return text
		}
		encoded, err := json.Marshal(object)
		if err == nil {
			return string(encoded)
		}
	}
	return statusText(value)
}

func statusAPIErrorText(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if text := CleanStatusText(statusText(payload["error"])); text != "" {
		return text
	}
	if statusAPITruthy(payload["error"]) {
		encoded, err := json.Marshal(payload["error"])
		if err == nil {
			return CleanStatusText(string(encoded))
		}
	}
	debug, ok := payload["debug"].(map[string]any)
	if !ok {
		return ""
	}
	if text := CleanStatusText(statusText(debug["error"])); text != "" {
		return text
	}
	if values, ok := debug["error"].(map[string]any); ok {
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			if text := CleanStatusText(statusText(values[key])); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func statusNumber(value any) int {
	switch typed := value.(type) {
	case json.Number:
		parsed, _ := strconv.Atoi(typed.String())
		return maxStatusNumber(parsed)
	case float64:
		return maxStatusNumber(int(typed))
	case int:
		return maxStatusNumber(typed)
	case int64:
		return maxStatusNumber(int(typed))
	default:
		parsed, _ := strconv.Atoi(strings.TrimSpace(statusText(value)))
		return maxStatusNumber(parsed)
	}
}

func maxStatusNumber(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

func statusText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := statusText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if text := statusText(typed["clean"]); text != "" {
			return text
		}
		if text := statusText(typed["name"]); text != "" {
			return text
		}
		if text := statusText(typed["text"]); text != "" {
			return text
		}
		if text := statusText(typed["extra"]); text != "" {
			return text
		}
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

// CleanStatusText 去除 Minecraft 颜色代码与控制字符并裁剪超长文本。
func CleanStatusText(value string) string {
	runes := []rune(value)
	cleaned := make([]rune, 0, len(runes))
	for index := 0; index < len(runes); index++ {
		if runes[index] == '§' && index+1 < len(runes) {
			index++
			continue
		}
		if runes[index] < 32 && runes[index] != '\n' && runes[index] != '\t' {
			continue
		}
		cleaned = append(cleaned, runes[index])
	}
	lines := strings.Split(string(cleaned), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			kept = append(kept, line)
		}
	}
	result := strings.Join(kept, "\n")
	if len([]rune(result)) > 300 {
		result = string([]rune(result)[:300])
	}
	return result
}

func probeFailure(err error) map[string]any {
	if err != nil {
		log.Printf("[STATUS] direct status probe failed: %v", err)
	}
	return map[string]any{"online": false, "players": map[string]int{"online": 0, "max": 0}, "version": "未知", "motd": "", "source": "direct", "error": "状态检测失败"}
}

func buildStatusHandshake(host string, port int) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, EncodeVarInt(0)...)
	payload = append(payload, EncodeVarInt(760)...)
	payload = append(payload, EncodeString(host)...)
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], uint16(port))
	payload = append(payload, portBytes[:]...)
	payload = append(payload, EncodeVarInt(1)...)
	return payload
}

// WriteStatusPacket 写入带长度前缀的 Minecraft Server List Ping 数据包。
func WriteStatusPacket(writer io.Writer, payload []byte) error {
	frame := append(EncodeVarInt(len(payload)), payload...)
	_, err := writer.Write(frame)
	return err
}

// ReadStatusPacket 读取带长度前缀的 Minecraft Server List Ping 数据包。
func ReadStatusPacket(reader io.Reader) ([]byte, error) {
	length, err := ReadVarInt(reader)
	if err != nil {
		return nil, err
	}
	if length < 0 || length > 4*1024*1024 {
		return nil, errors.New("Minecraft status 数据包过大")
	}
	frame := make([]byte, length)
	_, err = io.ReadFull(reader, frame)
	return frame, err
}

// EncodeVarInt 编码 Minecraft VarInt。
func EncodeVarInt(value int) []byte {
	if value < 0 {
		value = int(uint32(value))
	}
	encoded := make([]byte, 0, 5)
	for {
		current := byte(value & 0x7f)
		value >>= 7
		if value != 0 {
			current |= 0x80
		}
		encoded = append(encoded, current)
		if value == 0 {
			return encoded
		}
	}
}

// ReadVarInt 读取 Minecraft VarInt。
func ReadVarInt(reader io.Reader) (int, error) {
	value := 0
	for shift := 0; shift < 35; shift += 7 {
		var single [1]byte
		if _, err := io.ReadFull(reader, single[:]); err != nil {
			return 0, err
		}
		current := single[0]
		value |= int(current&0x7f) << shift
		if current&0x80 == 0 {
			return value, nil
		}
	}
	return 0, errors.New("Minecraft VarInt 过长")
}

// EncodeString 编码带 VarInt 长度前缀的 UTF-8 字符串。
func EncodeString(value string) []byte {
	data := []byte(value)
	return append(EncodeVarInt(len(data)), data...)
}

const (
	// MaxMinecraftMOTDDepth 限制 Minecraft JSON MOTD 文本组件的最大递归深度。
	MaxMinecraftMOTDDepth = 32
	maxMinecraftMOTDNodes = 256
	maxMinecraftMOTDRunes = 4096
)

// MinecraftDescription 安全展开 Minecraft JSON 文本组件并限制深度与节点数。
func MinecraftDescription(raw json.RawMessage) string {
	var b strings.Builder
	nodes := 0
	runes := 0
	appendMinecraftDescription(&b, raw, 0, &nodes, &runes)
	return b.String()
}

func appendMinecraftDescription(b *strings.Builder, raw json.RawMessage, depth int, nodes, runes *int) {
	if depth > MaxMinecraftMOTDDepth || *nodes >= maxMinecraftMOTDNodes || *runes >= maxMinecraftMOTDRunes {
		return
	}
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	*nodes++
	writeBounded := func(text string) {
		if text == "" || *runes >= maxMinecraftMOTDRunes {
			return
		}
		for _, r := range text {
			if *runes >= maxMinecraftMOTDRunes {
				break
			}
			b.WriteRune(r)
			*runes++
		}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		writeBounded(text)
		return
	}
	var component struct {
		Text  string            `json:"text"`
		Extra []json.RawMessage `json:"extra"`
	}
	if json.Unmarshal(raw, &component) != nil {
		return
	}
	writeBounded(component.Text)
	for _, extra := range component.Extra {
		if *nodes >= maxMinecraftMOTDNodes || *runes >= maxMinecraftMOTDRunes {
			break
		}
		appendMinecraftDescription(b, extra, depth+1, nodes, runes)
	}
}

func isPrivateOrLocalIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return true
		}
	}
	return false
}

func newSafeOutboundTransport(allowPrivate bool, blockedMessage string) *http.Transport {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(dialCtx, network, address)
			}
			host, port, splitErr := net.SplitHostPort(address)
			if splitErr != nil {
				return nil, errors.New("目标地址无效")
			}
			ips, lookupErr := net.DefaultResolver.LookupNetIP(dialCtx, "ip", host)
			if lookupErr != nil || len(ips) == 0 {
				return nil, errors.New("目标主机解析失败")
			}
			v4 := make([]netip.Addr, 0, len(ips))
			v6 := make([]netip.Addr, 0, len(ips))
			for _, ip := range ips {
				if isPrivateOrLocalIP(ip) {
					return nil, errors.New(blockedMessage)
				}
				unmapped := ip.Unmap()
				if unmapped.Is4() {
					v4 = append(v4, unmapped)
				} else {
					v6 = append(v6, unmapped)
				}
			}
			candidates := append(v4, v6...)
			var lastErr error
			for _, candidate := range candidates {
				conn, dialErr := dialer.DialContext(dialCtx, network, net.JoinHostPort(candidate.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, errors.New("目标主机连接失败")
		},
	}
}
