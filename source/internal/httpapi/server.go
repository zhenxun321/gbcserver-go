package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gbcserver/source/internal/logging"
	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

// Config 保存公开兼容接口展示的限制值。
type Config struct {
	// StaticFS 是内嵌的只读前端资源；磁盘目录优先，缺失文件再回退到此 FS。
	StaticFS                         fs.FS
	BodyLimitBytes                   int64 `json:"bodyLimitBytes"`
	MaxAvatarBytes                   int64 `json:"maxAvatarBytes"`
	MaxItemImageBytes                int64 `json:"maxItemImageBytes"`
	MaxCouponItemAmount              int   `json:"maxCouponItemAmount"`
	WebSessionTTL                    time.Duration
	SignTimezoneOffset               int
	SignTimezoneExplicit             bool
	MaxOnlineTime                    time.Duration
	ServerID                         string
	ShopEnabled                      bool
	ShopEnabledExplicit              bool
	MailEnabled                      bool
	MailEnabledExplicit              bool
	PortWebhookEnabled               bool
	PortWebhookEnabledExplicit       bool
	WebhookPath                      string
	StatusMonitorEnabled             bool
	StatusMonitorEnabledExplicit     bool
	StatusServers                    []StatusServerConfig
	StatusAPIs                       []StatusAPIConfig
	StatusTimeout                    time.Duration
	StatusCacheTTL                   time.Duration
	StatusMonitorInterval            time.Duration
	StatusAlertAfter                 time.Duration
	StatusAlertEmailEnabled          bool
	StatusAlertEmail                 string
	StatusAlertWebhookEnabled        bool
	StatusAlertWebhookURL            string
	StatusAlertWebhookMethod         string
	StatusAlertWebhookHeaders        string
	StatusAlertWebhookOutageBody     string
	StatusAlertWebhookRecoveryBody   string
	StatusAlertRecoveryEnabled       bool
	StatusAlertRecoveryExplicit      bool
	MojangLookup                     MojangLookup
	SRVLookup                        SRVLookupFunc
	MailSender                       MailSender
	AdminUsername                    string
	AdminPasswordHash                string
	AdminTOTPSecret                  string
	AdminSessionTTL                  time.Duration
	AdminPath                        string
	AdminControl                     func(string) error
	AccessLogFunc                    func(AccessLogEntry)
	CleanupInterval                  time.Duration
	RateLimitDisabled                bool
	AuthRateLimitBurst               int
	MailRateLimitBurst               int
	RateLimitWindow                  time.Duration
	AllowLegacyQuerySession          bool
	AllowLegacyQuerySessionExplicit  bool
	WebLoginThrottleEnabled          bool
	WebLoginThrottleEnabledExplicit  bool
	HideLoginUserEnumeration         bool
	HideLoginUserEnumerationExplicit bool
	StrictLocalAdminSetup            bool
	StrictLocalAdminSetupExplicit    bool
	PortWebhookAuthEnabled           bool
	PortWebhookAuthEnabledExplicit   bool
	PortWebhookSecret                string
	TrustedProxies                   string
	AllowLegacyGetAPI                bool
	AllowLegacyGetAPIExplicit        bool
	AppVersion                       string
	UpdateCheckEnabled               bool
	UpdateCheckEnabledExplicit       bool
	UpdateCheckInterval              time.Duration
	UpdateCheckAPIBase               string
	UpdateCheckRepo                  string
	UpdateCheckEndpoint              string
	UpdateHTTPClient                 *http.Client
	DataDir                          string
	ReadDB                           *sql.DB
	DBPath                           string
	DBBackupEnabled                  bool
	DBBackupEnabledExplicit          bool
	DBBackupInterval                 time.Duration
	DBBackupKeepCount                int
	DBBackupDir                      string
	PluginStatusProvider             func() []plugin.EndpointStatus
	PluginNodeTracker                *plugin.NodeTracker
	OnLogConfigChange                func(logging.Config)
}

const (
	StatusRecordTypeA   = "a"
	StatusRecordTypeSRV = "srv"
)

// NormalizeStatusRecordType 规范化状态探测记录类型；空值默认为 A/AAAA+端口。
// NormalizeStatusRecordType normalizes the status probe record type; an empty value defaults to A/AAAA plus port.
func NormalizeStatusRecordType(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "a", "aaaa", "a/aaaa", "port":
		return StatusRecordTypeA, nil
	case "srv":
		return StatusRecordTypeSRV, nil
	default:
		return "", fmt.Errorf("记录类型必须是 a 或 srv: %q", value)
	}
}

// SRVLookupFunc 用于查询 Minecraft SRV 记录，默认走系统 DNS 解析器，测试可注入桩函数。
// SRVLookupFunc queries Minecraft SRV records; production uses the system resolver and tests may inject a stub.
type SRVLookupFunc func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)

// StatusServerConfig 描述可选的 Minecraft 状态探测目标。
type StatusServerConfig struct {
	Name, Host  string
	DefaultPort int
	RecordType  string
	ServerID    string
}

// StatusAPIConfig 描述一个可替换的第三方 Minecraft 状态接口。
// URLTemplate 支持 {host}、{port} 和 {hostport} 占位符。
type StatusAPIConfig struct {
	Name        string
	URLTemplate string
}

// MojangLookup 查询在线模式下的 Minecraft 正版 UUID。
type MojangLookup interface {
	Lookup(ctx context.Context, username string) (string, error)
}

var defaultStatusAPIs = []StatusAPIConfig{
	{Name: "api.mcsrvstat.us", URLTemplate: "https://api.mcsrvstat.us/3/{hostport}"},
	{Name: "mcapi.us", URLTemplate: "https://mcapi.us/server/status?ip={host}&port={port}"},
	{Name: "api.minetools.eu", URLTemplate: "https://api.minetools.eu/ping/{host}/{port}"},
}

// MailMessage 描述支持纯文本和 HTML 的邮件内容。
// MailMessage describes an email with plain-text and optional HTML content.
type MailMessage struct {
	To       string
	Subject  string
	TextBody string
	HTMLBody string
}

// MailSender 是注册和密码找回的可替换邮件接口。
type MailSender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// RichMailSender 是支持 HTML + 纯文本多部分邮件的可选扩展接口。
// RichMailSender is an optional extension for multipart HTML and plain-text email.
type RichMailSender interface {
	SendMessage(ctx context.Context, message MailMessage) error
}

// Server 提供 Go Web 服务的 HTTP 路由和旧 /api 参数解析基础。
type Server struct {
	DB                       *sql.DB
	ReadDB                   *sql.DB
	Config                   Config
	staticDir                string
	avatarDir                string
	staticFS                 fs.FS
	mux                      *http.ServeMux
	handler                  http.Handler
	rateLimiter              *ipRateLimiter
	sessions                 *sessionStore
	adminSessions            *sessionStore
	adminAPIKeyThrottle      *plugin.AuthFailureThrottle
	plugins                  *plugin.SQLiteService
	pluginNodes              *plugin.NodeTracker
	publicPluginHandler      *plugin.Handler
	adminSetupMu             sync.Mutex
	adminConfigMu            sync.RWMutex
	avatarUploadMu           sync.Mutex
	failureMu                sync.Mutex
	adminFailures            map[string]adminFailure
	lastAdminLockoutResetAt  int64
	webFailureMu             sync.Mutex
	webLoginFailures         map[string]adminFailure
	adminTOTPEnrollMu        sync.Mutex
	adminTOTPEnrollments     map[string]adminTOTPEnrollment
	configStore              store.ConfigStore
	trustedProxyMu           sync.RWMutex
	trustedProxyVer          uint64
	trustedProxyInit         bool
	trustedProxyCache        []netip.Prefix
	securityPolicyMu         sync.RWMutex
	securityPolicyVer        uint64
	securityPolicyInit       bool
	securityPolicyCache      securityPolicy
	mailCooldownMu           sync.Mutex
	mailCooldowns            map[string]time.Time
	verificationMu           sync.Mutex
	verifications            map[string]verificationRecord
	statusHTTPClient         *http.Client
	statusMu                 sync.Mutex
	statusCache              map[string]statusCacheEntry
	statusRespMu             sync.RWMutex
	statusRespJSON           []byte
	statusRespExpiresAt      time.Time
	minecraftItemsMu         sync.RWMutex
	minecraftItemsJSON       []byte
	minecraftItemsExpiresAt  time.Time
	statusMonitorStarted     bool
	statusMonitorStartedAt   int64
	statusMonitorResetCh     chan struct{}
	statusFlightMu           sync.Mutex
	statusFlights            map[string]*statusFlightCall
	leaderboardMu            sync.Mutex
	leaderboardGen           uint64
	leaderboardCache         map[string]leaderboardCacheEntry
	leaderboardFlights       map[string]*leaderboardFlightCall
	shopCacheMu              sync.RWMutex
	shopCacheGen             uint64
	shopCacheItemsJSON       []byte
	shopCacheExpiresAt       time.Time
	shopItemSeq              atomic.Int64
	cleanupMu                sync.Mutex
	cleanupStarted           bool
	updateMu                 sync.Mutex
	updateStatus             UpdateCheckStatus
	updateCheckerStarted     bool
	backupMu                 sync.Mutex
	backupOpMu               sync.Mutex
	backupStarted            bool
	backupLastRunAt          int64
	backupLastFile           string
	backupLastError          string
	minecraftItemsBaseURL    string
	minecraftItemsHTTPClient *http.Client
}

type leaderboardCacheEntry struct {
	Payload   []byte
	ExpiresAt time.Time
}

type leaderboardFlightCall struct {
	done    chan struct{}
	payload []byte
	err     error
}

type statusFlightCall struct {
	done chan struct{}
	data map[string]any
}

type verificationRecord struct {
	Code, Name, PasswordHash, UUID string
	UserID                         int64
	FailedAttempts                 int
	ExpiresAt                      time.Time
	Kind                           string
}
type statusCacheEntry struct {
	Data      map[string]any
	ExpiresAt time.Time
}

var legacyMethods = map[string]struct{}{
	"getAllUsers": {}, "createUser": {}, "activateUser": {}, "banUser": {}, "unbanUser": {},
	"deleteUser": {}, "updateEmail": {}, "changePassword": {}, "addShopItem": {},
	"updateShopItem": {}, "deleteShopItem": {}, "getShopItems": {}, "purchaseItem": {},
	"generateCoupon": {}, "useCoupon": {}, "getCoupons": {}, "deleteCoupon": {},
	"login": {}, "logout": {}, "regist": {}, "verifyRegist": {},
	"repasswd": {}, "verifyCode": {},
}

// New 创建 Web 路由。静态目录为空时只启用 API，不提供文件服务。
func New(db *sql.DB, staticDir, avatarDir string, config Config) (*Server, error) {
	if db == nil {
		return nil, errors.New("Web SQLite 未初始化")
	}
	if config.BodyLimitBytes <= 0 {
		config.BodyLimitBytes = 25_000_000
	}
	if config.MaxAvatarBytes <= 0 {
		config.MaxAvatarBytes = 10 * 1024 * 1024
	}
	if config.MaxItemImageBytes <= 0 {
		config.MaxItemImageBytes = 5 * 1024 * 1024
	}
	if config.MaxCouponItemAmount <= 0 {
		config.MaxCouponItemAmount = 2304
	}
	if config.WebSessionTTL <= 0 {
		config.WebSessionTTL = time.Hour
	}
	if config.AdminSessionTTL <= 0 {
		config.AdminSessionTTL = time.Hour
	}
	if !config.SignTimezoneExplicit {
		config.SignTimezoneOffset = 8
	}
	if config.MaxOnlineTime <= 0 {
		config.MaxOnlineTime = time.Duration(3214080000000) * time.Millisecond
	}
	if strings.TrimSpace(config.ServerID) == "" {
		config.ServerID = "default"
	}
	if strings.TrimSpace(config.WebhookPath) == "" {
		config.WebhookPath = "/webhook/update-port"
	}
	if config.StatusTimeout <= 0 {
		config.StatusTimeout = 5 * time.Second
	}
	if config.StatusCacheTTL <= 0 {
		config.StatusCacheTTL = 25 * time.Second
	}
	if config.StatusMonitorInterval <= 0 {
		config.StatusMonitorInterval = time.Minute
	}
	if config.StatusAlertAfter <= 0 {
		config.StatusAlertAfter = 2 * time.Minute
	}
	if !config.StatusAlertRecoveryExplicit {
		config.StatusAlertRecoveryEnabled = true
	}
	if config.StatusAPIs == nil {
		config.StatusAPIs = append([]StatusAPIConfig(nil), defaultStatusAPIs...)
	}
	if strings.TrimSpace(staticDir) != "" {
		abs, err := filepath.Abs(staticDir)
		if err != nil {
			return nil, fmt.Errorf("解析静态目录失败: %w", err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("静态目录不可用: %w", err)
		}
		if !info.IsDir() {
			return nil, errors.New("静态资源路径必须是目录")
		}
		staticDir = abs
	}
	if strings.TrimSpace(avatarDir) != "" {
		abs, err := filepath.Abs(avatarDir)
		if err != nil {
			return nil, fmt.Errorf("解析头像目录失败: %w", err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("头像目录不可用: %w", err)
		}
		if !info.IsDir() {
			return nil, errors.New("头像资源路径必须是目录")
		}
		avatarDir = abs
	}
	plugins := plugin.NewSQLiteService(db)
	plugins.ReadDB = config.ReadDB
	plugins.LoginTimezoneOffsetHours = config.SignTimezoneOffset
	statusTransport := newSafeOutboundTransport(false, "已拦截私网或本机状态 API 目标")
	server := &Server{
		DB:                   db,
		ReadDB:               config.ReadDB,
		Config:               config,
		staticDir:            staticDir,
		avatarDir:            avatarDir,
		staticFS:             config.StaticFS,
		mux:                  http.NewServeMux(),
		rateLimiter:          newIPRateLimiter(config.RateLimitDisabled, config.AuthRateLimitBurst, config.MailRateLimitBurst, config.RateLimitWindow),
		sessions:             newSessionStore(),
		adminSessions:        newSessionStore(),
		plugins:              plugins,
		adminFailures:        make(map[string]adminFailure),
		webLoginFailures:     make(map[string]adminFailure),
		adminTOTPEnrollments: make(map[string]adminTOTPEnrollment),
		mailCooldowns:        make(map[string]time.Time),
		verifications:        make(map[string]verificationRecord),
		statusHTTPClient:     &http.Client{Transport: statusTransport},
		statusCache:          make(map[string]statusCacheEntry),
		statusFlights:        make(map[string]*statusFlightCall),
		leaderboardCache:     make(map[string]leaderboardCacheEntry),
		leaderboardFlights:   make(map[string]*leaderboardFlightCall),
		configStore:          store.NewConfigStore(db, config.ReadDB),
	}
	if err := repairLegacyShopImages(context.Background(), db); err != nil {
		return nil, fmt.Errorf("修复旧商品图片引用失败: %w", err)
	}
	server.lastAdminLockoutResetAt = server.readAdminLockoutResetAt(context.Background())
	server.initAdminAPIKeyThrottle()
	server.initPublicPluginHandler()
	server.routes()
	server.handler = server.buildHandler(server.mux)
	return server, nil
}

// readDB 返回并发只读连接池；测试或内存库未单独配置时自动回退到主连接 s.DB。
func (s *Server) readDB() *sql.DB {
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

// ServeHTTP 使 Server 可直接交给 net/http。
func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if s.handler != nil {
		s.handler.ServeHTTP(writer, request)
		return
	}
	s.mux.ServeHTTP(writer, request)
}

func (s *Server) routes() {
	s.mux.HandleFunc("/healthz", s.handleHealth)
	s.mux.HandleFunc("/api/publicConfig", s.handlePublicConfig)
	s.mux.HandleFunc("/api/webLogin", s.handleWebLogin)
	s.mux.HandleFunc("/api/webLogout", s.handleWebLogout)
	s.mux.HandleFunc("/api/adminLogin", s.handleAdminLogin)
	s.mux.HandleFunc("/api/admin/status", s.handleAdminStatus)
	s.mux.HandleFunc("/api/admin/setup", s.handleAdminSetup)
	s.mux.HandleFunc("/api/admin/totp/begin", s.handleAdminTOTPBegin)
	s.mux.HandleFunc("/api/admin/totp/confirm", s.handleAdminTOTPConfirm)
	s.mux.HandleFunc("/api/admin/totp/disable", s.handleAdminTOTPDisable)
	s.mux.HandleFunc("/api/admin/config", s.handleAdminConfig)
	s.mux.HandleFunc("/api/admin/security/lockouts", s.handleAdminSecurityLockouts)
	s.mux.HandleFunc("/api/admin/mail/preview", s.handleAdminMailPreview)
	s.mux.HandleFunc("/api/admin/mail/test", s.handleAdminMailTest)
	s.mux.HandleFunc("/api/admin/alert/webhook/test", s.handleAdminAlertWebhookTest)
	s.mux.HandleFunc("/api/admin/plugin-tokens", s.handleAdminPluginTokens)
	s.mux.HandleFunc("/api/admin/plugin-tokens/", s.handleAdminPluginToken)
	s.mux.HandleFunc("/api/admin/api-keys", s.handleAdminAPIKeys)
	s.mux.HandleFunc("/api/admin/api-keys/", s.handleAdminAPIKeyItem)
	s.mux.HandleFunc("/api/admin/servers", s.handleAdminServers)
	s.mux.HandleFunc("/api/admin/servers/", s.handleAdminServerItem)
	s.mux.HandleFunc("/api/admin/control", s.handleAdminControl)
	s.mux.HandleFunc("/api/admin/update", s.handleAdminUpdate)
	s.mux.HandleFunc("/api/admin/backups/list", s.handleAdminBackupsList)
	s.mux.HandleFunc("/api/admin/backups/create", s.handleAdminBackupsCreate)
	s.mux.HandleFunc("/api/admin/backups/download", s.handleAdminBackupsDownload)
	s.mux.HandleFunc("/api/admin/backups/delete", s.handleAdminBackupsDelete)
	s.mux.HandleFunc("/api/admin/backups/export", s.handleAdminBackupsExport)
	s.mux.HandleFunc("/api/admin/backups/import", s.handleAdminBackupsImport)
	s.mux.HandleFunc("/api/admin/minecraft-items", s.handleAdminMinecraftItems)
	s.mux.HandleFunc("/api/admin/minecraft-items/sync", s.handleAdminMinecraftItemsSync)
	s.mux.HandleFunc("/api/admin/minecraft-items/custom", s.handleAdminMinecraftItemsCustom)
	s.mux.HandleFunc("/api/userInfo", s.handleUserInfo)
	s.mux.HandleFunc("/api/sign", s.handleSign)
	s.mux.HandleFunc("/api/signHistory", s.handleSignHistory)
	s.mux.HandleFunc("/api/leaderboard", s.handleLeaderboard)
	s.mux.HandleFunc("/api/uploadAvatar", s.handleUploadAvatar)
	s.mux.HandleFunc("/api/uploadItemImage", s.handleUploadItemImage)
	s.mux.HandleFunc("/api/serverStatus", s.handleServerStatus)
	s.mux.HandleFunc(s.Config.WebhookPath+"/health", s.handleWebhookHealth)
	s.mux.HandleFunc(s.Config.WebhookPath, s.handleWebhook)
	s.mux.HandleFunc("/api", s.handleLegacyAPI)
	s.mux.HandleFunc("/ports", s.handlePorts)
	if s.avatarDir != "" {
		avatarHandler := http.StripPrefix("/avatars/", http.FileServer(noDirListingFS{base: http.Dir(s.avatarDir)}))
		s.mux.Handle("/avatars/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			avatarHandler.ServeHTTP(w, r)
		}))
	}
	var fileServer http.Handler
	if s.staticDir != "" || s.staticFS != nil {
		var staticFiles fs.FS
		switch {
		case s.staticFS != nil && s.staticDir != "":
			staticFiles = fallbackFS{primary: os.DirFS(s.staticDir), fallback: s.staticFS}
		case s.staticFS != nil:
			staticFiles = s.staticFS
		default:
			staticFiles = os.DirFS(s.staticDir)
		}
		fileServer = http.FileServer(noDirListingFS{base: http.FS(staticFiles)})
		s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/login.html", http.StatusFound)
				return
			}
			if isIndexHomepageAsset(r.URL.Path) {
				http.NotFound(w, r)
				return
			}
			// 管理页面只能经由管理员入口访问，不能直接猜测静态文件名绕过入口。
			if isProtectedAdminAsset(r.URL.Path) {
				http.NotFound(w, r)
				return
			}
			applyStaticCacheControl(w, r.URL.Path)
			fileServer.ServeHTTP(w, r)
		}))
	}
	adminPath := strings.TrimSuffix(strings.TrimSpace(s.Config.AdminPath), "/")
	if adminPath == "" {
		adminPath = "/admin"
	}
	// 管理员安全入口只由配置决定，禁止把入口暴露到玩家页面或静态文件索引。
	if !strings.HasPrefix(adminPath, "/") {
		adminPath = "/" + adminPath
	}
	s.mux.HandleFunc(adminPath, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, adminPath+"/", http.StatusPermanentRedirect)
	})
	s.mux.Handle(adminPath+"/", http.StripPrefix(adminPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		if r.URL.Path == "" || r.URL.Path == "/" {
			r.URL.Path = "/admin.html"
		}
		if !isProtectedAdminAsset(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		if fileServer != nil {
			fileServer.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})))
}

func applyStaticCacheControl(w http.ResponseWriter, requestPath string) {
	ext := strings.ToLower(path.Ext(path.Clean(requestPath)))
	switch ext {
	case ".css", ".js", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".ico", ".woff", ".woff2":
		w.Header().Set("Cache-Control", "public, max-age=3600")
	case ".html", "":
		w.Header().Set("Cache-Control", "no-cache")
	}
}

func isProtectedAdminAsset(requestPath string) bool {
	switch strings.ToLower(path.Clean(requestPath)) {
	case "/admin.html", "/admin.css", "/admin-config.js", "/admin-legacy.js", "/admin-tokens.js", "/i18n-admin.js":
		return true
	default:
		return false
	}
}

func isIndexHomepageAsset(requestPath string) bool {
	switch strings.ToLower(path.Clean(requestPath)) {
	case "/index.html":
		return true
	default:
		return false
	}
}

// fallbackFS 优先使用程序内嵌的管理页面与共享样式，其余可写或自定义资源优先读取部署目录。
// English: Serve embedded admin pages and shared styles first; use deployment files for other writable or custom assets.
type fallbackFS struct {
	primary  fs.FS
	fallback fs.FS
}

func (f fallbackFS) Open(name string) (fs.File, error) {
	adminAsset := isProtectedAdminAsset("/" + name)
	sharedMaterialStyles := strings.EqualFold(path.Clean("/"+name), "/material.css")
	if adminAsset || sharedMaterialStyles {
		if file, err := f.fallback.Open(name); err == nil {
			return file, nil
		}
	}
	if file, err := f.primary.Open(name); err == nil {
		return file, nil
	}
	return f.fallback.Open(name)
}

func (s *Server) handleHealth(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodPost {
		writer.Header().Set("Allow", "GET, POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
	defer cancel()
	if err := s.DB.PingContext(ctx); err != nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]any{"status": "unavailable"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"status": "ok", "version": s.currentAppVersion()})
}

func (s *Server) handlePublicConfig(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	publicServers := make([]map[string]any, 0)
	defaultServerID := s.resolveDefaultServerID(request.Context())
	if list, err := s.serverStore().List(request.Context(), true); err == nil {
		for _, srv := range list {
			publicServers = append(publicServers, map[string]any{
				"serverId":    srv.ServerID,
				"name":        srv.Name,
				"description": srv.Description,
				"isDefault":   srv.ServerID == defaultServerID,
			})
		}
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"success":              true,
		"version":              s.currentAppVersion(),
		"shopEnabled":          s.isShopEnabled(request.Context()),
		"statusMonitorEnabled": s.isStatusMonitorEnabled(request.Context()),
		"announcement":         s.publicAnnouncement(request.Context(), time.Now()),
		"defaultServerId":      defaultServerID,
		"servers":              publicServers,
		"limits": map[string]any{
			"maxAvatarBytes":              s.Config.MaxAvatarBytes,
			"maxItemImageBytes":           s.Config.MaxItemImageBytes,
			"maxCouponItemAmount":         s.Config.MaxCouponItemAmount,
			"configuredMaxAvatarBytes":    s.Config.MaxAvatarBytes,
			"configuredMaxItemImageBytes": s.Config.MaxItemImageBytes,
			"bodyLimitBytes":              s.Config.BodyLimitBytes,
		},
	})
}

func (s *Server) isShopEnabled(ctx context.Context) bool {
	if s.DB != nil {
		if value, exists, err := s.configStore.Get(ctx, "shopEnabled"); err == nil && exists {
			if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(value)); parseErr == nil {
				return parsed
			}
		}
	}
	if s.Config.ShopEnabledExplicit {
		return s.Config.ShopEnabled
	}
	return true
}

func (s *Server) isMailEnabled(ctx context.Context) bool {
	if s.DB != nil {
		if value, exists, err := s.configStore.Get(ctx, "mailEnabled"); err == nil && exists {
			if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(value)); parseErr == nil {
				return parsed
			}
		}
	}
	if s.Config.MailEnabledExplicit {
		return s.Config.MailEnabled
	}
	return s.Config.MailSender != nil
}

func (s *Server) isPortWebhookEnabled(ctx context.Context) bool {
	if s.DB != nil {
		if value, exists, err := s.configStore.Get(ctx, "portWebhookEnabled"); err == nil && exists {
			if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(value)); parseErr == nil {
				return parsed
			}
		}
	}
	if s.Config.PortWebhookEnabledExplicit {
		return s.Config.PortWebhookEnabled
	}
	return true
}

func (s *Server) isStatusMonitorEnabled(ctx context.Context) bool {
	if s.DB != nil {
		if value, exists, err := s.configStore.Get(ctx, "statusMonitorEnabled"); err == nil && exists {
			if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(value)); parseErr == nil {
				return parsed
			}
		}
	}
	if s.Config.StatusMonitorEnabledExplicit {
		return s.Config.StatusMonitorEnabled
	}
	return true
}

func (s *Server) handlePorts(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	rows, err := s.readDB().QueryContext(request.Context(), "SELECT key, port FROM ports ORDER BY key")
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "Internal Server Error"})
		return
	}
	defer rows.Close()
	ports := make(map[string]int)
	for rows.Next() {
		var key string
		var port int
		if err := rows.Scan(&key, &port); err != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "Internal Server Error"})
			return
		}
		ports[key] = port
	}
	if err := rows.Err(); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "Internal Server Error"})
		return
	}
	writeJSON(writer, http.StatusOK, ports)
}

func (s *Server) handleLegacyAPI(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	params, err := parseLegacyParams(request, s.Config.BodyLimitBytes, s.allowLegacyQuerySession(request.Context()))
	if err != nil {
		writePlain(writer, http.StatusBadRequest, "请求参数不合法")
		return
	}
	for _, key := range []string{"method", "name", "username", "session", "code", "token", "itemId", "id"} {
		if value, ok := params[key].(string); ok && strings.Contains(value, " ") {
			writePlain(writer, http.StatusBadRequest, "禁止在关键参数中传入空格！")
			return
		}
	}
	if jsTruthy(params["uuid"]) {
		writePlain(writer, http.StatusBadRequest, "禁止传入UUID！")
		return
	}
	if jsTruthy(params["loginTime"]) || jsTruthy(params["onlineTime"]) {
		writePlain(writer, http.StatusBadRequest, "禁止传入时间参数！")
		return
	}
	method, _ := params["method"].(string)
	if _, ok := legacyMethods[method]; !ok {
		writePlain(writer, http.StatusOK, "传入参数错误！")
		return
	}
	// 保留旧分发器的必填字段门槛；缺参请求不进入鉴权或业务分支。
	var required []string
	switch method {
	case "getAllUsers", "generateCoupon":
		required = []string{"session"}
	case "createUser":
		required = []string{"name", "passwd", "email", "session"}
	case "activateUser", "banUser", "unbanUser", "deleteUser":
		required = []string{"name", "session"}
	case "updateEmail":
		required = []string{"name", "newEmail", "session"}
	case "changePassword":
		required = []string{"name", "oldpasswd", "newpasswd"}
	case "deleteShopItem":
		required = []string{"itemId"}
	case "purchaseItem":
		required = []string{"username", "itemId"}
	case "deleteCoupon":
		required = []string{"code", "session"}
	case "logout":
		required = []string{"name"}
	case "verifyRegist", "verifyCode":
		required = []string{"email", "code"}
	case "repasswd":
		required = []string{"name", "newpasswd"}
	case "regist":
		required = []string{"name", "passwd", "email"}
	}
	if hasForbiddenAPIKeyQuery(request) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return
	}
	hasHeaderAdminAuth := extractAdminAPIKey(request) != "" || strings.TrimSpace(request.Header.Get("X-Admin-Session")) != ""
	for _, key := range required {
		if key == "session" && hasHeaderAdminAuth {
			continue
		}
		if !jsTruthy(params[key]) {
			writePlain(writer, http.StatusOK, "传入参数错误！")
			return
		}
	}
	if !s.enforceLegacyRateLimit(writer, request, method) {
		return
	}
	switch method {
	case "login":
		s.handleAuthorize(writer, request, params)
		return
	case "logout":
		s.handleLogout(writer, request, params)
		return
	case "getShopItems":
		s.handleShopItems(writer, request)
		return
	case "regist", "verifyRegist", "repasswd", "verifyCode":
		s.handleVerificationMethod(writer, request, method, params)
		return
	case "useCoupon":
		// 兑换码必须走独立 coupon listener，不能在 Web listener 上绕过 scope 与来源 ACL。
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "兑换接口需要独立令牌"})
		return
	case "getAllUsers", "createUser", "activateUser", "banUser", "unbanUser", "deleteUser", "updateEmail", "changePassword",
		"addShopItem", "updateShopItem", "deleteShopItem", "purchaseItem", "generateCoupon", "getCoupons", "deleteCoupon":
		s.handleAdminLegacyMethod(writer, request, method, params)
		return
	}
	writeJSON(writer, http.StatusNotImplemented, map[string]any{
		"success": false,
		"message": "功能迁移中: " + method,
	})
}

func (s *Server) handleAuthorize(writer http.ResponseWriter, request *http.Request, params map[string]any) {
	name := strings.TrimSpace(paramString(params["name"]))
	if name == "" {
		writePlain(writer, http.StatusOK, "传入参数错误！")
		return
	}
	if strings.EqualFold(name, "admin") {
		writePlain(writer, http.StatusOK, "管理员账号请使用管理员登录")
		return
	}
	if strings.Contains(name, "@") {
		writePlain(writer, http.StatusOK, "用户名不能包含@符号！")
		return
	}
	username, ok := s.sessions.Get(paramString(params["session"]))
	if !ok || !strings.EqualFold(username, name) {
		writePlain(writer, http.StatusOK, "会话无效或已过期，请重新登录")
		return
	}
	var userID int64
	var canonicalName, passwordHash, status string
	err := s.DB.QueryRowContext(request.Context(),
		"SELECT id,name,password_hash,status FROM users WHERE name_key = ? LIMIT 1", strings.ToLower(username)).
		Scan(&userID, &canonicalName, &passwordHash, &status)
	if errors.Is(err, sql.ErrNoRows) {
		writePlain(writer, http.StatusOK, "您不在数据库中，请注册！")
		return
	}
	if err != nil {
		writePlain(writer, http.StatusOK, "服务器内部错误")
		return
	}
	if status == "banned" {
		writePlain(writer, http.StatusOK, "登录失败：账号已被封禁！")
		return
	}
	if status == "inactive" {
		writePlain(writer, http.StatusOK, "登录失败：账号未激活，请联系管理员！")
		return
	}
	if password := paramString(params["passwd"]); password != "" && bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)) != nil {
		writePlain(writer, http.StatusOK, "登录失败：密码错误！")
		return
	}
	duration := s.Config.MaxOnlineTime
	if requested, err := parseInteger(params["time"]); err == nil && requested > 0 && requested <= int64(s.Config.MaxOnlineTime/time.Millisecond) {
		duration = time.Duration(requested) * time.Millisecond
	}
	rawServerID := strings.TrimSpace(paramString(params["serverId"]))
	if rawServerID == "" {
		rawServerID = strings.TrimSpace(paramString(params["server_id"]))
	}
	targetServerIDs, resolveErr := s.resolveLoginTargetServers(request.Context(), rawServerID)
	if resolveErr != nil {
		writePlain(writer, http.StatusOK, "登录失败："+resolveErr.Error())
		return
	}
	var previouslyAuthorized bool
	for _, targetServerID := range targetServerIDs {
		var wasAuthorized bool
		if err := s.DB.QueryRowContext(request.Context(),
			"SELECT EXISTS(SELECT 1 FROM plugin_online_sessions WHERE server_id=? AND user_id=? AND authorized_until>?)",
			targetServerID, userID, time.Now().UnixMilli()).Scan(&wasAuthorized); err != nil {
			writePlain(writer, http.StatusOK, "服务器内部错误")
			return
		}
		if wasAuthorized {
			previouslyAuthorized = true
		}
		if err := s.plugins.AuthorizePlayer(request.Context(), targetServerID, canonicalName, duration); err != nil {
			if err.Error() == "账号当前不可登录" {
				writePlain(writer, http.StatusOK, "登录失败：账号未激活，请联系管理员！")
			} else {
				writePlain(writer, http.StatusOK, "服务器内部错误")
			}
			return
		}
	}
	loginAt := time.Now()
	if _, err := s.DB.ExecContext(request.Context(),
		"UPDATE users SET last_login = ?,updated_at = ? WHERE id = ?",
		localSignTimestamp(loginAt, s.Config.SignTimezoneOffset), loginAt.UnixMilli(), userID); err != nil {
		writePlain(writer, http.StatusOK, "服务器内部错误")
		return
	}
	if previouslyAuthorized {
		writePlain(writer, http.StatusOK, "你的再次登录已确认，时间已延长，当前在线时间"+formatDuration(duration))
	} else if len(targetServerIDs) > 1 {
		writePlain(writer, http.StatusOK, "玩家名称"+canonicalName+"已确认登录（已授权 "+strconv.Itoa(len(targetServerIDs))+" 个服务器）"+formatDuration(duration))
	} else {
		writePlain(writer, http.StatusOK, "玩家名称"+canonicalName+"已确认登录"+formatDuration(duration))
	}
}

func (s *Server) resolveDefaultServerID(ctx context.Context) string {
	if s.DB != nil {
		if id, err := s.serverStore().DefaultServerID(ctx, s.Config.ServerID); err == nil && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	if strings.TrimSpace(s.Config.ServerID) != "" {
		return strings.TrimSpace(s.Config.ServerID)
	}
	return store.DefaultServerID
}

func (s *Server) resolveLoginTargetServers(ctx context.Context, rawServerID string) ([]string, error) {
	trimmed := strings.TrimSpace(rawServerID)
	if trimmed == "" {
		return []string{s.resolveDefaultServerID(ctx)}, nil
	}
	if strings.EqualFold(trimmed, "all") || trimmed == "*" {
		enabledServers, err := s.serverStore().List(ctx, true)
		if err != nil {
			return nil, errors.New("读取服务器列表失败")
		}
		if len(enabledServers) == 0 {
			return []string{s.resolveDefaultServerID(ctx)}, nil
		}
		ids := make([]string, 0, len(enabledServers))
		for _, srv := range enabledServers {
			ids = append(ids, srv.ServerID)
		}
		return ids, nil
	}
	validated, err := store.ValidateServerID(trimmed)
	if err != nil {
		return nil, errors.New("目标服务器 ID 无效")
	}
	enabled, err := s.serverStore().IsEnabled(ctx, validated)
	if err != nil {
		return nil, errors.New("校验目标服务器失败")
	}
	if !enabled {
		return nil, errors.New("目标服务器不存在或未启用！")
	}
	return []string{validated}, nil
}

func (s *Server) handleLogout(writer http.ResponseWriter, request *http.Request, params map[string]any) {
	name := strings.TrimSpace(paramString(params["name"]))
	username, ok := s.sessions.Get(paramString(params["session"]))
	if !ok || !strings.EqualFold(username, name) {
		writePlain(writer, http.StatusOK, "会话无效或已过期，请重新登录")
		return
	}
	rawServerID := strings.TrimSpace(paramString(params["serverId"]))
	if rawServerID == "" {
		rawServerID = strings.TrimSpace(paramString(params["server_id"]))
	}
	var targetServerIDs []string
	if rawServerID == "" || strings.EqualFold(rawServerID, "all") || rawServerID == "*" {
		seen := make(map[string]struct{})
		if rows, err := s.readDB().QueryContext(request.Context(), `
			SELECT DISTINCT pos.server_id
			FROM plugin_online_sessions pos
			JOIN users u ON u.id = pos.user_id
			WHERE u.name_key = ?`, strings.ToLower(username)); err == nil {
			for rows.Next() {
				var sid string
				if rows.Scan(&sid) == nil && strings.TrimSpace(sid) != "" {
					seen[sid] = struct{}{}
					targetServerIDs = append(targetServerIDs, sid)
				}
			}
			rows.Close()
		}
		defaultID := s.resolveDefaultServerID(request.Context())
		if _, exists := seen[defaultID]; !exists {
			targetServerIDs = append(targetServerIDs, defaultID)
		}
	} else {
		validated, err := store.ValidateServerID(rawServerID)
		if err != nil {
			writePlain(writer, http.StatusOK, "目标服务器 ID 无效")
			return
		}
		targetServerIDs = []string{validated}
	}
	anyClosed := false
	for _, targetServerID := range targetServerIDs {
		result, err := s.plugins.Logout(request.Context(), targetServerID, username)
		if err != nil {
			writePlain(writer, http.StatusOK, "服务器内部错误")
			return
		}
		if result.AuthorizationClosed {
			anyClosed = true
		}
	}
	if !anyClosed {
		writePlain(writer, http.StatusOK, "玩家"+username+"现在不是登录状态！")
		return
	}
	writePlain(writer, http.StatusOK, "玩家"+username+"已退出登录！")
}

func (s *Server) handleSign(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	params, err := parseLegacyParams(request, s.Config.BodyLimitBytes, s.allowLegacyQuerySession(request.Context()))
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"success": false, "message": "请求参数不合法"})
		return
	}
	sessionID := request.Header.Get("X-Web-Session")
	if sessionID == "" {
		sessionID = paramString(params["session"])
	}
	username, ok := s.sessions.Get(sessionID)
	if !ok || (paramString(params["username"]) != "" && !strings.EqualFold(paramString(params["username"]), username)) {
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	now := time.Now()
	date := localSignDate(now, s.Config.SignTimezoneOffset)
	yesterday := localSignDate(now.Add(-24*time.Hour), s.Config.SignTimezoneOffset)
	tx, err := s.DB.BeginTx(request.Context(), nil)
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	defer tx.Rollback()
	var userID int64
	var userStatus string
	if err := tx.QueryRowContext(request.Context(), "SELECT id, status FROM users WHERE name_key = ?", strings.ToLower(username)).Scan(&userID, &userStatus); errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(username)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	} else if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if userStatus != "active" {
		s.sessions.DeleteUser(username)
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	var totalDays, consecutiveDays, points int64
	var lastSign sql.NullString
	err = tx.QueryRowContext(request.Context(), `
		SELECT total_days,consecutive_days,last_sign,points
		FROM sign_accounts WHERE user_id = ?`, userID).Scan(&totalDays, &consecutiveDays, &lastSign, &points)
	if errors.Is(err, sql.ErrNoRows) {
		totalDays, consecutiveDays, points = 0, 0, 0
	} else if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	var existing int
	if err := tx.QueryRowContext(request.Context(), "SELECT COUNT(*) FROM sign_history WHERE user_id = ? AND sign_date = ?", userID, date).Scan(&existing); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if existing > 0 {
		if err := tx.Commit(); err != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
			return
		}
		state, err := s.signState(request.Context(), userID, date)
		if err != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
			return
		}
		state["success"], state["message"] = false, "今天已经签到过了"
		writeJSON(writer, http.StatusOK, state)
		return
	}
	streak := int64(1)
	if lastSign.Valid && lastSign.String == yesterday {
		streak = consecutiveDays + 1
	}
	bonusDays := streak
	if bonusDays > 7 {
		bonusDays = 7
	}
	awarded := int64(10) + bonusDays*5
	totalDays++
	points += awarded
	_, err = tx.ExecContext(request.Context(), `
		INSERT INTO sign_accounts(user_id,total_days,consecutive_days,last_sign,points,updated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET total_days=excluded.total_days,
		consecutive_days=excluded.consecutive_days,last_sign=excluded.last_sign,
		points=excluded.points,updated_at=excluded.updated_at`, userID, totalDays, streak, date, points, now.UnixMilli())
	if err == nil {
		_, err = tx.ExecContext(request.Context(), "INSERT INTO sign_history(user_id,sign_date,signed_at) VALUES(?,?,?)", userID, date, now.UnixMilli())
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if err := tx.Commit(); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	s.invalidateLeaderboardCache()
	state, err := s.signState(request.Context(), userID, date)
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	state["success"], state["message"] = true, "签到成功"
	state["pointsAwarded"] = awarded
	state["totalPoints"] = points
	writeJSON(writer, http.StatusOK, state)
}

func (s *Server) handleSignHistory(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	username, ok := s.webSessionFromRequest(request)
	requested := strings.TrimSpace(request.URL.Query().Get("username"))
	if request.Method == http.MethodPost && requested == "" && request.Body != nil {
		if params, err := parseLegacyParams(request, s.Config.BodyLimitBytes, s.allowLegacyQuerySession(request.Context())); err == nil {
			requested = strings.TrimSpace(paramString(params["username"]))
		}
	}
	if !ok || (requested != "" && !strings.EqualFold(requested, username)) {
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	userID, active, err := s.ensureActiveWebUser(request.Context(), username)
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if !active {
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	state, err := s.signState(request.Context(), userID, localSignDate(time.Now(), s.Config.SignTimezoneOffset))
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	state["success"], state["username"] = true, username
	writeJSON(writer, http.StatusOK, state)
}

const leaderboardCacheTTL = 20 * time.Second

func (s *Server) invalidateLeaderboardCache() {
	s.leaderboardMu.Lock()
	s.leaderboardGen++
	if s.leaderboardCache != nil {
		clear(s.leaderboardCache)
	}
	s.leaderboardMu.Unlock()
}

func (s *Server) cachedLeaderboardPayload(ctx context.Context) ([]byte, error) {
	const cacheKey = "default"
	now := time.Now()

	s.leaderboardMu.Lock()
	if entry, ok := s.leaderboardCache[cacheKey]; ok && now.Before(entry.ExpiresAt) {
		payload := entry.Payload
		s.leaderboardMu.Unlock()
		return payload, nil
	}
	if flight, ok := s.leaderboardFlights[cacheKey]; ok {
		s.leaderboardMu.Unlock()
		select {
		case <-flight.done:
			return flight.payload, flight.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	gen := s.leaderboardGen
	flight := &leaderboardFlightCall{done: make(chan struct{})}
	if s.leaderboardFlights == nil {
		s.leaderboardFlights = make(map[string]*leaderboardFlightCall)
	}
	s.leaderboardFlights[cacheKey] = flight
	s.leaderboardMu.Unlock()

	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	payload, err := s.queryLeaderboardPayload(queryCtx)
	flight.payload = payload
	flight.err = err

	s.leaderboardMu.Lock()
	if err == nil && s.leaderboardGen == gen {
		if s.leaderboardCache == nil {
			s.leaderboardCache = make(map[string]leaderboardCacheEntry)
		}
		s.leaderboardCache[cacheKey] = leaderboardCacheEntry{
			Payload:   payload,
			ExpiresAt: time.Now().Add(leaderboardCacheTTL),
		}
	}
	delete(s.leaderboardFlights, cacheKey)
	close(flight.done)
	s.leaderboardMu.Unlock()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return payload, err
}

func (s *Server) queryLeaderboardPayload(ctx context.Context) ([]byte, error) {
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT u.name,u.avatar_filename,u.online_time_ms,u.last_login,
		COALESCE(a.consecutive_days,0),COALESCE(a.points,0)
		FROM users u LEFT JOIN sign_accounts a ON a.user_id=u.id
		WHERE u.status='active'
		ORDER BY COALESCE(a.points,0) DESC,u.online_time_ms DESC,u.name COLLATE NOCASE ASC
		LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type leaderboardPlayer struct {
		Name            string `json:"name"`
		Avatar          any    `json:"avatar"`
		OnlineTime      int64  `json:"onlineTime"`
		LastLogin       any    `json:"lastLogin"`
		ConsecutiveDays int64  `json:"consecutiveDays"`
		Points          int64  `json:"points"`
	}
	type leaderboardResponse struct {
		Success bool                `json:"success"`
		Players []leaderboardPlayer `json:"players"`
	}
	players := make([]leaderboardPlayer, 0, 32)
	for rows.Next() {
		var name string
		var avatar, lastLogin sql.NullString
		var onlineTime, consecutiveDays, points int64
		if err := rows.Scan(&name, &avatar, &onlineTime, &lastLogin, &consecutiveDays, &points); err != nil {
			return nil, err
		}
		var avatarURL any
		if avatar.Valid {
			avatarURL = "/avatars/" + filepath.Base(avatar.String)
		}
		players = append(players, leaderboardPlayer{
			Name:            name,
			Avatar:          avatarURL,
			OnlineTime:      onlineTime,
			LastLogin:       displayLastLogin(lastLogin, s.Config.SignTimezoneOffset),
			ConsecutiveDays: consecutiveDays,
			Points:          points,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(leaderboardResponse{Success: true, Players: players})
}

func (s *Server) handleLeaderboard(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	if hasForbiddenAPIKeyQuery(request) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return
	}
	webSessionID := request.Header.Get("X-Web-Session")
	if webSessionID == "" && s.allowLegacyQuerySession(request.Context()) {
		webSessionID = request.URL.Query().Get("session")
	}
	adminSessionID := request.Header.Get("X-Admin-Session")
	webUser, webOK := s.sessions.Get(webSessionID)
	_, adminOK := s.adminSessions.Get(adminSessionID)
	if !adminOK {
		if rawKey := extractAdminAPIKey(request); rawKey != "" {
			res, status, msg := s.verifyAdminAPIKey(request, rawKey, adminScopeUsers)
			if !res.OK {
				writeJSON(writer, status, map[string]any{"success": false, "message": msg})
				return
			}
			adminOK = true
		}
	}
	if webOK && !adminOK {
		if _, active, err := s.ensureActiveWebUser(request.Context(), webUser); err != nil {
			writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
			return
		} else if !active {
			webOK = false
		}
	}
	if !webOK && !adminOK {
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	payload, err := s.cachedLeaderboardPayload(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(payload)
}

func (s *Server) webSessionFromRequest(request *http.Request) (string, bool) {
	sessionID := request.Header.Get("X-Web-Session")
	if sessionID == "" && s.allowLegacyQuerySession(request.Context()) {
		sessionID = request.URL.Query().Get("session")
	}
	return s.sessions.Get(sessionID)
}

func (s *Server) signState(ctx context.Context, userID int64, today string) (map[string]any, error) {
	var totalDays, consecutiveDays, points int64
	var lastSign sql.NullString
	err := s.readDB().QueryRowContext(ctx, "SELECT total_days,consecutive_days,last_sign,points FROM sign_accounts WHERE user_id = ?", userID).Scan(&totalDays, &consecutiveDays, &lastSign, &points)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	history := make(map[string]bool)
	rows, err := s.readDB().QueryContext(ctx, "SELECT sign_date FROM sign_history WHERE user_id = ? ORDER BY sign_date", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, err
		}
		history[date] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	last := ""
	if lastSign.Valid {
		last = lastSign.String
	}
	return map[string]any{
		"today": today, "timezoneOffsetHours": s.Config.SignTimezoneOffset,
		"signHistory": history, "consecutiveDays": consecutiveDays,
		"totalDays": totalDays, "points": points, "lastSign": last,
	}, nil
}

func localSignDate(value time.Time, offsetHours int) string {
	return value.UTC().Add(time.Duration(offsetHours) * time.Hour).Format("2006-01-02")
}

func localSignTimestamp(value time.Time, offsetHours int) string {
	return value.UTC().Add(time.Duration(offsetHours) * time.Hour).Format("2006-01-02 15:04:05")
}

func displayLastLogin(value sql.NullString, offsetHours int) any {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value.String)); err == nil {
		return localSignTimestamp(parsed, offsetHours)
	}
	return value.String
}

func paramString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(typed)
	}
}

func parseInteger(value any) (int64, error) {
	if number, ok := value.(json.Number); ok {
		return number.Int64()
	}
	return strconv.ParseInt(strings.TrimSpace(paramString(value)), 10, 64)
}

func formatDuration(value time.Duration) string {
	seconds := int64(value / time.Second)
	if seconds <= 0 {
		return "0秒"
	}
	days := seconds / 86400
	seconds %= 86400
	hours := seconds / 3600
	seconds %= 3600
	minutes := seconds / 60
	seconds %= 60
	var parts []string
	if days > 0 {
		parts = append(parts, strconv.FormatInt(days, 10)+"天")
	}
	if hours > 0 {
		parts = append(parts, strconv.FormatInt(hours, 10)+"小时")
	}
	if minutes > 0 {
		parts = append(parts, strconv.FormatInt(minutes, 10)+"分钟")
	}
	if seconds > 0 {
		parts = append(parts, strconv.FormatInt(seconds, 10)+"秒")
	}
	return strings.Join(parts, "")
}

func (s *Server) handleWebLogin(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	params, err := ParseLegacyParams(request, s.Config.BodyLimitBytes)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"success": false, "message": "用户名和密码不能为空"})
		return
	}
	username, _ := params["username"].(string)
	password, _ := params["password"].(string)
	if username == "" || password == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"success": false, "message": "用户名和密码不能为空"})
		return
	}
	pol := s.securityPolicy(request.Context())
	throttleEnabled := pol.WebLoginThrottleEnabled
	hideEnum := pol.HideLoginUserEnumeration
	clientIP := s.clientIP(request)
	if throttleEnabled {
		if retryAfter := s.webLoginRetryAfterForRequest(clientIP, username, time.Now()); retryAfter > 0 {
			seconds := int(math.Ceil(retryAfter.Seconds()))
			writer.Header().Set("Retry-After", strconv.Itoa(seconds))
			writeJSON(writer, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("登录尝试次数过多，请在 %d 秒后再试", seconds)})
			return
		}
	}
	recordFailure := func(defaultMessage string) {
		if throttleEnabled {
			if blocked := s.recordWebLoginFailureForRequest(clientIP, username, time.Now(), pol); blocked > 0 {
				seconds := int(math.Ceil(blocked.Seconds()))
				writer.Header().Set("Retry-After", strconv.Itoa(seconds))
				writeJSON(writer, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("登录尝试次数过多，请在 %d 秒后再试", seconds)})
				return
			}
		}
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": defaultMessage})
	}
	var userID int64
	var canonicalName, passwordHash, status string
	var email string
	err = s.readDB().QueryRowContext(request.Context(), `
		SELECT id,name,password_hash,status,email
		FROM users WHERE name_key = ? LIMIT 1`, strings.ToLower(strings.TrimSpace(username))).
		Scan(&userID, &canonicalName, &passwordHash, &status, &email)
	if errors.Is(err, sql.ErrNoRows) {
		if hideEnum {
			// 消除用户不存在时的耗时侧信道差异。
			dummyBcryptCompare(password)
			recordFailure("用户名或密码错误")
		} else {
			recordFailure("用户不存在")
		}
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)) != nil {
		if hideEnum {
			recordFailure("用户名或密码错误")
		} else {
			recordFailure("密码错误")
		}
		return
	}
	if status == "banned" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "账号已被封禁"})
		return
	}
	if status == "inactive" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "账号未激活"})
		return
	}
	if throttleEnabled {
		s.clearWebLoginFailuresForRequest(clientIP, username)
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	sessionID := base64.RawURLEncoding.EncodeToString(random[:])
	loginAt := time.Now()
	expireAt := loginAt.Add(s.Config.WebSessionTTL)
	s.sessions.PutWithLimit(sessionID, canonicalName, expireAt, pol.MaxSessionsPerUser)
	if _, err := s.DB.ExecContext(request.Context(),
		"UPDATE users SET last_login = ?,updated_at = ? WHERE id = ?",
		localSignTimestamp(loginAt, s.Config.SignTimezoneOffset), loginAt.UnixMilli(), userID); err != nil {
		s.sessions.Delete(sessionID)
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "session": sessionID, "username": canonicalName, "message": "登录成功"})
}

func (s *Server) handleWebLogout(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sessionID := strings.TrimSpace(request.Header.Get("X-Web-Session"))
	if sessionID == "" {
		if params, err := parseLegacyParams(request, s.Config.BodyLimitBytes, s.allowLegacyQuerySession(request.Context())); err == nil {
			sessionID = strings.TrimSpace(paramString(params["session"]))
		}
	}
	if sessionID != "" {
		s.sessions.Delete(sessionID)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "已退出登录"})
}

func (s *Server) handleUserInfo(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	requestedName := strings.TrimSpace(request.URL.Query().Get("username"))
	if request.Method == http.MethodPost && requestedName == "" && request.Body != nil {
		if params, err := parseLegacyParams(request, s.Config.BodyLimitBytes, s.allowLegacyQuerySession(request.Context())); err == nil {
			requestedName = strings.TrimSpace(paramString(params["username"]))
		}
	}
	sessionID := request.Header.Get("X-Web-Session")
	if sessionID == "" && s.allowLegacyQuerySession(request.Context()) {
		sessionID = request.URL.Query().Get("session")
	}
	username, ok := s.sessions.Get(sessionID)
	if !ok || (requestedName != "" && !strings.EqualFold(requestedName, username)) {
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	var userID int64
	var joinDate, userStatus string
	var onlineTime, points int64
	var lastLogin sql.NullString
	var avatar sql.NullString
	var online, authorized int
	now := time.Now().UnixMilli()
	err := s.readDB().QueryRowContext(request.Context(), `
		SELECT u.id, u.status, u.join_date, u.online_time_ms, u.last_login, u.avatar_filename,
		       COALESCE(sa.points, 0),
		       COALESCE(CASE WHEN pos.lease_expires_at > ? THEN 1 ELSE 0 END, 0),
		       COALESCE(CASE WHEN pos.authorized_until > ? AND (pos.lease_expires_at IS NULL OR pos.lease_expires_at <= ?) THEN 1 ELSE 0 END, 0)
		FROM users u
		LEFT JOIN sign_accounts sa ON sa.user_id = u.id
		LEFT JOIN plugin_online_sessions pos ON pos.user_id = u.id AND pos.server_id = ?
		WHERE u.name_key = ?
		LIMIT 1`, now, now, now, s.Config.ServerID, strings.ToLower(username)).
		Scan(&userID, &userStatus, &joinDate, &onlineTime, &lastLogin, &avatar, &points, &online, &authorized)
	if errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(username)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if userStatus != "active" {
		s.sessions.DeleteUser(username)
		writeJSON(writer, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	serverStatus := "offline"
	if online > 0 {
		serverStatus = "online"
	} else if authorized > 0 {
		serverStatus = "authorized"
	}
	serverStatuses := make(map[string]string)
	if enabledServers, listErr := s.serverStore().List(request.Context(), true); listErr == nil {
		for _, srv := range enabledServers {
			serverStatuses[srv.ServerID] = "offline"
		}
	}
	if rows, qErr := s.readDB().QueryContext(request.Context(), `
		SELECT server_id,
		       COALESCE(CASE WHEN lease_expires_at > ? THEN 1 ELSE 0 END, 0),
		       COALESCE(CASE WHEN authorized_until > ? AND (lease_expires_at IS NULL OR lease_expires_at <= ?) THEN 1 ELSE 0 END, 0)
		FROM plugin_online_sessions
		WHERE user_id = ?`, now, now, now, userID); qErr == nil {
		for rows.Next() {
			var sid string
			var isOnline, isAuth int
			if rows.Scan(&sid, &isOnline, &isAuth) == nil {
				st := "offline"
				if isOnline > 0 {
					st = "online"
					serverStatus = "online"
				} else if isAuth > 0 {
					st = "authorized"
					if serverStatus != "online" {
						serverStatus = "authorized"
					}
				}
				serverStatuses[sid] = st
			}
		}
		rows.Close()
	}
	var avatarPath any
	if avatar.Valid && avatar.String != "" {
		avatarPath = "/avatars/" + filepath.Base(avatar.String)
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"success": true, "username": username, "points": points, "joinDate": joinDate,
		"onlineTime": onlineTime, "lastLogin": displayLastLogin(lastLogin, s.Config.SignTimezoneOffset), "avatarPath": avatarPath,
		"serverStatus": serverStatus, "serverStatuses": serverStatuses,
	})
}

const shopItemsCacheTTL = 15 * time.Second

func (s *Server) invalidateShopItemsCache() {
	if s == nil {
		return
	}
	s.shopCacheMu.Lock()
	s.shopCacheGen++
	s.shopCacheItemsJSON = nil
	s.shopCacheExpiresAt = time.Time{}
	s.shopCacheMu.Unlock()
}

func (s *Server) getShopItemsJSON(ctx context.Context) (json.RawMessage, error) {
	now := time.Now()
	s.shopCacheMu.RLock()
	if len(s.shopCacheItemsJSON) > 0 && now.Before(s.shopCacheExpiresAt) {
		cached := s.shopCacheItemsJSON
		s.shopCacheMu.RUnlock()
		return json.RawMessage(cached), nil
	}
	gen := s.shopCacheGen
	s.shopCacheMu.RUnlock()

	rows, err := s.readDB().QueryContext(ctx, `
		SELECT id,name,item_id,amount,points,stock,image,description,COALESCE(server_id,''),created_at,updated_at
		FROM shop_items ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, name, itemID, image, description, serverID, createdAt string
		var amount, points int64
		var stock sql.NullInt64
		var updatedAt sql.NullString
		if err := rows.Scan(&id, &name, &itemID, &amount, &points, &stock, &image, &description, &serverID, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		var stockValue any
		if stock.Valid {
			stockValue = stock.Int64
		}
		item := map[string]any{"id": id, "name": name, "itemId": itemID, "amount": amount, "points": points, "stock": stockValue, "image": image, "description": description, "serverId": serverID, "createdAt": createdAt}
		if updatedAt.Valid {
			item["updatedAt"] = updatedAt.String
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	s.shopCacheMu.Lock()
	if s.shopCacheGen == gen {
		s.shopCacheItemsJSON = encoded
		s.shopCacheExpiresAt = time.Now().Add(shopItemsCacheTTL)
	}
	s.shopCacheMu.Unlock()
	return json.RawMessage(encoded), nil
}

func (s *Server) handleShopItems(writer http.ResponseWriter, request *http.Request) {
	if !s.allowPOSTOrLegacy(writer, request, http.MethodGet) {
		return
	}
	if hasForbiddenAPIKeyQuery(request) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return
	}
	adminSession := request.Header.Get("X-Admin-Session")
	_, isAdmin := s.adminSessions.Get(adminSession)
	if !isAdmin {
		if rawKey := extractAdminAPIKey(request); rawKey != "" {
			res, status, msg := s.verifyAdminAPIKey(request, rawKey, adminScopeShop)
			if !res.OK {
				writeJSON(writer, status, map[string]any{"success": false, "message": msg})
				return
			}
			isAdmin = true
		}
	}
	shopEnabled := s.isShopEnabled(request.Context())
	if !shopEnabled && !isAdmin {
		writer.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, proxy-revalidate")
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "disabled": true, "shopEnabled": false, "message": "管理员未启用商城"})
		return
	}
	itemsJSON, err := s.getShopItemsJSON(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "获取商品列表失败"})
		return
	}
	writer.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, proxy-revalidate")
	writer.Header().Set("Pragma", "no-cache")
	writer.Header().Set("Expires", "0")
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "shopEnabled": shopEnabled, "items": itemsJSON})
}

func nullStringValue(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

// ParseLegacyParams 按旧 Express 顺序合并 query、body 和 session header。
func ParseLegacyParams(request *http.Request, bodyLimit int64) (map[string]any, error) {
	return parseLegacyParams(request, bodyLimit, true)
}

func parseLegacyParams(request *http.Request, bodyLimit int64, allowQuerySession bool) (map[string]any, error) {
	if bodyLimit <= 0 {
		bodyLimit = 25_000_000
	}
	params := make(map[string]any)
	for key, values := range request.URL.Query() {
		if !allowQuerySession && key == "session" {
			continue
		}
		if len(values) > 0 {
			params[key] = values[0]
		}
	}
	if request.Body != nil {
		limited := http.MaxBytesReader(nil, request.Body, bodyLimit)
		body, err := io.ReadAll(limited)
		request.Body = io.NopCloser(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			contentType := strings.ToLower(strings.TrimSpace(strings.Split(request.Header.Get("Content-Type"), ";")[0]))
			switch {
			case contentType == "application/json" || strings.HasSuffix(contentType, "+json"):
				var bodyParams map[string]any
				decoder := json.NewDecoder(bytes.NewReader(body))
				decoder.UseNumber()
				if err := decoder.Decode(&bodyParams); err != nil {
					return nil, err
				}
				for key, value := range bodyParams {
					params[key] = value
				}
			case contentType == "application/x-www-form-urlencoded":
				bodyParams, err := url.ParseQuery(string(body))
				if err != nil {
					return nil, err
				}
				for key, values := range bodyParams {
					if len(values) > 0 {
						params[key] = values[0]
					}
				}
			}
		}
	}
	if !jsTruthy(params["session"]) {
		if value := request.Header.Get("X-Admin-Session"); value != "" {
			params["session"] = value
		} else if value := request.Header.Get("X-Web-Session"); value != "" {
			params["session"] = value
		}
	}
	return params, nil
}

func jsTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case json.Number:
		return typed.String() != "0" && typed.String() != "0.0"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return true
	}
}

type noDirListingFS struct {
	base http.FileSystem
}

func (f noDirListingFS) Open(name string) (http.File, error) {
	file, err := f.base.Open(name)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return nil, statErr
	}
	if info.IsDir() {
		_ = file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

func writePlain(writer http.ResponseWriter, status int, value string) {
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer.WriteHeader(status)
	_, _ = io.WriteString(writer, value)
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
