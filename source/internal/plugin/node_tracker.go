package plugin

import (
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultPluginAuthMaxFailures = 15
	defaultPluginAuthWindow      = 10 * time.Minute
	defaultPluginAuthLock        = 15 * time.Minute
	maxAuthThrottleEntries       = 10000
	multiIPConflictWindow        = 5 * time.Minute
	defaultNodeHeartbeatTimeout  = 90 * time.Second
)

// AuthFailurePolicy 配置插件鉴权失败（401）的 IP 级防爆破阈值。
type AuthFailurePolicy struct {
	MaxFailures  int
	Window       time.Duration
	LockDuration time.Duration
}

type authFailureRecord struct {
	count       int
	windowFrom  time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

// AuthFailureThrottle 追踪插件接口 401 鉴权失败的源 IP，在公网暴露场景下防止 Token 暴力猜测。
type AuthFailureThrottle struct {
	mu      sync.Mutex
	entries map[string]*authFailureRecord
	Now     func() time.Time
	Policy  func() AuthFailurePolicy
}

// NewAuthFailureThrottle 创建插件鉴权失败限流器。
func NewAuthFailureThrottle(policy func() AuthFailurePolicy) *AuthFailureThrottle {
	return &AuthFailureThrottle{
		entries: make(map[string]*authFailureRecord),
		Now:     time.Now,
		Policy:  policy,
	}
}

func (t *AuthFailureThrottle) now() time.Time {
	if t != nil && t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *AuthFailureThrottle) policy() AuthFailurePolicy {
	p := AuthFailurePolicy{
		MaxFailures:  defaultPluginAuthMaxFailures,
		Window:       defaultPluginAuthWindow,
		LockDuration: defaultPluginAuthLock,
	}
	if t != nil && t.Policy != nil {
		custom := t.Policy()
		if custom.MaxFailures > 0 {
			p.MaxFailures = custom.MaxFailures
		}
		if custom.Window > 0 {
			p.Window = custom.Window
		}
		if custom.LockDuration > 0 {
			p.LockDuration = custom.LockDuration
		}
	}
	return p
}

// CheckLocked 检查指定源 IP 当前是否处于鉴权失败封禁期内。
func (t *AuthFailureThrottle) CheckLocked(ip string) (bool, time.Duration) {
	if t == nil {
		return false, 0
	}
	key := strings.TrimSpace(ip)
	if key == "" {
		return false, 0
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	rec, ok := t.entries[key]
	if !ok {
		return false, 0
	}
	if rec.lockedUntil.After(now) {
		return true, rec.lockedUntil.Sub(now)
	}
	return false, 0
}

// RecordFailure 记录一次 401 鉴权失败，达到阈值后触发短封并返回是否已锁定。
func (t *AuthFailureThrottle) RecordFailure(ip string) (bool, time.Duration) {
	if t == nil {
		return false, 0
	}
	key := strings.TrimSpace(ip)
	if key == "" {
		return false, 0
	}
	now := t.now()
	pol := t.policy()

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[string]*authFailureRecord)
	}
	if len(t.entries) >= maxAuthThrottleEntries {
		for k, v := range t.entries {
			if !v.lockedUntil.After(now) && now.Sub(v.lastSeen) > pol.Window*2 {
				delete(t.entries, k)
			}
		}
		if len(t.entries) >= maxAuthThrottleEntries {
			clear(t.entries)
		}
	}
	rec, ok := t.entries[key]
	if !ok || now.Sub(rec.windowFrom) > pol.Window {
		rec = &authFailureRecord{
			count:      1,
			windowFrom: now,
			lastSeen:   now,
		}
		t.entries[key] = rec
	} else {
		rec.count++
		rec.lastSeen = now
	}
	if rec.count >= pol.MaxFailures {
		rec.lockedUntil = now.Add(pol.LockDuration)
		rec.count = 0
		rec.windowFrom = now
		return true, pol.LockDuration
	}
	return false, 0
}

// Reset 在指定 IP 鉴权成功后清空失败计数（不影响正在锁定中的条目，调用方应在 CheckLocked 通过后再调）。
func (t *AuthFailureThrottle) Reset(ip string) {
	if t == nil {
		return
	}
	key := strings.TrimSpace(ip)
	if key == "" {
		return
	}
	t.mu.Lock()
	delete(t.entries, key)
	t.mu.Unlock()
}

// NodeStatus 描述统一控制台中单个游戏服务器节点的实时连接状态。
type NodeStatus struct {
	ServerID                 string   `json:"serverId"`
	Ready                    bool     `json:"ready"`
	LastHandshakeAt          int64    `json:"lastHandshakeAt,omitempty"`
	LastHeartbeatAt          int64    `json:"lastHeartbeatAt,omitempty"`
	ReadyAt                  int64    `json:"readyAt,omitempty"`
	ServerVersion            string   `json:"serverVersion,omitempty"`
	PluginVersion            string   `json:"pluginVersion,omitempty"`
	HeartbeatIntervalSeconds int      `json:"heartbeatIntervalSeconds,omitempty"`
	OnlinePlayers            int      `json:"onlinePlayers"`
	LastRemoteIP             string   `json:"lastRemoteIp,omitempty"`
	Transport                string   `json:"transport,omitempty"`
	RecentIPs                []string `json:"recentIps,omitempty"`
	MultiIPConflict          bool     `json:"multiIpConflict,omitempty"`
}

type trackedNode struct {
	serverID                 string
	lastHandshakeAt          time.Time
	lastHeartbeatAt          time.Time
	lastActivityAt           time.Time
	readyAt                  time.Time
	serverVersion            string
	pluginVersion            string
	heartbeatIntervalSeconds int
	onlinePlayers            int
	lastRemoteIP             string
	transport                string
	recentIPSeen             map[string]time.Time
}

// NodeTracker 按 server_id 独立追踪所有接入统一控制台的游戏服节点（兼容内网与公网接入）。
type NodeTracker struct {
	mu    sync.RWMutex
	nodes map[string]*trackedNode
	Now   func() time.Time
}

// NewNodeTracker 创建多节点运行时状态追踪器。
func NewNodeTracker() *NodeTracker {
	return &NodeTracker{
		nodes: make(map[string]*trackedNode),
		Now:   time.Now,
	}
}

func (t *NodeTracker) now() time.Time {
	if t != nil && t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Record 记录一次来自 MC 插件的握手或心跳事件。
func (t *NodeTracker) Record(act MCActivity) {
	if t == nil {
		return
	}
	serverID := strings.TrimSpace(act.ServerID)
	if serverID == "" {
		return
	}
	when := act.OccurredAt
	if when.IsZero() {
		when = t.now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.nodes == nil {
		t.nodes = make(map[string]*trackedNode)
	}
	node, ok := t.nodes[serverID]
	if !ok {
		node = &trackedNode{
			serverID:     serverID,
			readyAt:      when,
			recentIPSeen: make(map[string]time.Time),
		}
		t.nodes[serverID] = node
	} else {
		timeout := nodeHeartbeatTimeout(node.heartbeatIntervalSeconds)
		if !node.lastActivityAt.IsZero() && when.Sub(node.lastActivityAt) >= timeout {
			node.readyAt = when
		}
	}
	node.lastActivityAt = when
	if act.Event == "handshake" {
		node.lastHandshakeAt = when
	} else if act.Event == "heartbeat" {
		node.lastHeartbeatAt = when
		if act.OnlinePlayers >= 0 {
			node.onlinePlayers = act.OnlinePlayers
		}
	}
	if act.ServerVersion != "" {
		node.serverVersion = act.ServerVersion
	}
	if act.PluginVersion != "" {
		node.pluginVersion = act.PluginVersion
	}
	if act.HeartbeatIntervalSeconds > 0 {
		node.heartbeatIntervalSeconds = act.HeartbeatIntervalSeconds
	}
	if act.Transport != "" {
		node.transport = act.Transport
	}
	if ip := strings.TrimSpace(act.RemoteIP); ip != "" {
		node.lastRemoteIP = ip
		if node.recentIPSeen == nil {
			node.recentIPSeen = make(map[string]time.Time)
		}
		node.recentIPSeen[ip] = when
		for seenIP, seenAt := range node.recentIPSeen {
			if when.Sub(seenAt) > multiIPConflictWindow {
				delete(node.recentIPSeen, seenIP)
			}
		}
	}
}

// Remove 移除已删除服务器节点的内存运行时状态，防止节点列表或更新状态残留幽灵记录。
func (t *NodeTracker) Remove(serverID string) {
	if t == nil {
		return
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return
	}
	t.mu.Lock()
	delete(t.nodes, serverID)
	t.mu.Unlock()
}

// Get 返回指定 server_id 的当前状态快照。
func (t *NodeTracker) Get(serverID string, now time.Time) (NodeStatus, bool) {
	if t == nil {
		return NodeStatus{}, false
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return NodeStatus{}, false
	}
	if now.IsZero() {
		now = t.now()
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	node, ok := t.nodes[serverID]
	if !ok {
		return NodeStatus{}, false
	}
	return buildNodeStatus(node, now), true
}

// Snapshot 返回全部已连接过节点的有序状态快照。
func (t *NodeTracker) Snapshot(now time.Time) []NodeStatus {
	if t == nil {
		return []NodeStatus{}
	}
	if now.IsZero() {
		now = t.now()
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]NodeStatus, 0, len(t.nodes))
	for _, node := range t.nodes {
		out = append(out, buildNodeStatus(node, now))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ServerID < out[j].ServerID
	})
	return out
}

func nodeHeartbeatTimeout(intervalSeconds int) time.Duration {
	if intervalSeconds <= 0 {
		return defaultNodeHeartbeatTimeout
	}
	d := time.Duration(intervalSeconds) * 3 * time.Second
	if d < defaultNodeHeartbeatTimeout {
		return defaultNodeHeartbeatTimeout
	}
	return d
}

func buildNodeStatus(node *trackedNode, now time.Time) NodeStatus {
	timeout := nodeHeartbeatTimeout(node.heartbeatIntervalSeconds)
	ready := !node.lastActivityAt.IsZero() && now.Sub(node.lastActivityAt) < timeout
	recentIPs := make([]string, 0, len(node.recentIPSeen))
	nonLoopbackCount := 0
	for ip, seenAt := range node.recentIPSeen {
		if now.Sub(seenAt) <= multiIPConflictWindow {
			recentIPs = append(recentIPs, ip)
			parsed := net.ParseIP(strings.Trim(ip, "[]"))
			if parsed == nil || !parsed.IsLoopback() {
				nonLoopbackCount++
			}
		}
	}
	sort.Strings(recentIPs)
	status := NodeStatus{
		ServerID:                 node.serverID,
		Ready:                    ready,
		ServerVersion:            node.serverVersion,
		PluginVersion:            node.pluginVersion,
		HeartbeatIntervalSeconds: node.heartbeatIntervalSeconds,
		OnlinePlayers:            node.onlinePlayers,
		LastRemoteIP:             node.lastRemoteIP,
		Transport:                node.transport,
		RecentIPs:                recentIPs,
		MultiIPConflict:          nonLoopbackCount >= 2,
	}
	if !node.lastHandshakeAt.IsZero() {
		status.LastHandshakeAt = node.lastHandshakeAt.UnixMilli()
	}
	if !node.lastHeartbeatAt.IsZero() {
		status.LastHeartbeatAt = node.lastHeartbeatAt.UnixMilli()
	}
	if !node.readyAt.IsZero() {
		status.ReadyAt = node.readyAt.UnixMilli()
	}
	return status
}
