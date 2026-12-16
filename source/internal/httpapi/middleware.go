package httpapi

import (
	"compress/gzip"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAuthRateLimitBurst = 30
	defaultMailRateLimitBurst = 10
	defaultRateLimitWindow    = time.Minute
	maxRateLimitBuckets       = 20000
)

// AccessLogEntry 表示脱敏后的单次 HTTP 请求访问日志，不含 query 参数、Cookie 或会话头。
type AccessLogEntry struct {
	Method   string
	Path     string
	Status   int
	Bytes    int
	Duration time.Duration
	RemoteIP string
}

type rateLimitBucket struct {
	tokens     float64
	lastRefill time.Time
	lastSeen   time.Time
}

type ipRateLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*rateLimitBucket
	now      func() time.Time
	window   time.Duration
	authMax  int
	mailMax  int
	disabled bool
}

func newIPRateLimiter(disabled bool, authBurst, mailBurst int, window time.Duration) *ipRateLimiter {
	if authBurst <= 0 {
		authBurst = defaultAuthRateLimitBurst
	}
	if mailBurst <= 0 {
		mailBurst = defaultMailRateLimitBurst
	}
	if window <= 0 {
		window = defaultRateLimitWindow
	}
	return &ipRateLimiter{
		buckets:  make(map[string]*rateLimitBucket),
		now:      time.Now,
		window:   window,
		authMax:  authBurst,
		mailMax:  mailBurst,
		disabled: disabled,
	}
}

func (l *ipRateLimiter) Allow(category, remoteIP string) (bool, time.Duration) {
	if l == nil || l.disabled {
		return true, 0
	}
	maxTokens := l.limitForCategory(category)
	if maxTokens <= 0 {
		return true, 0
	}
	now := l.now()
	refillRate := float64(maxTokens) / l.window.Seconds()
	key := category + ":" + remoteIP

	l.mu.Lock()
	defer l.mu.Unlock()

	bucket, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxRateLimitBuckets {
			staleAfter := l.window * 2
			if staleAfter < 2*time.Minute {
				staleAfter = 2 * time.Minute
			}
			for k, b := range l.buckets {
				if now.Sub(b.lastSeen) >= staleAfter {
					delete(l.buckets, k)
				}
			}
			if len(l.buckets) >= maxRateLimitBuckets {
				for k := range l.buckets {
					delete(l.buckets, k)
					if len(l.buckets) < maxRateLimitBuckets {
						break
					}
				}
			}
		}
		l.buckets[key] = &rateLimitBucket{
			tokens:     float64(maxTokens - 1),
			lastRefill: now,
			lastSeen:   now,
		}
		return true, 0
	}

	elapsed := now.Sub(bucket.lastRefill).Seconds()
	if elapsed > 0 {
		bucket.tokens = math.Min(float64(maxTokens), bucket.tokens+elapsed*refillRate)
		bucket.lastRefill = now
	}
	bucket.lastSeen = now
	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}
	waitSeconds := (1 - bucket.tokens) / refillRate
	retryAfter := time.Duration(math.Ceil(waitSeconds * float64(time.Second)))
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	return false, retryAfter
}

func (l *ipRateLimiter) Prune(now time.Time) int {
	if l == nil {
		return 0
	}
	staleAfter := l.window * 2
	if staleAfter < 2*time.Minute {
		staleAfter = 2 * time.Minute
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	removed := 0
	for key, bucket := range l.buckets {
		if now.Sub(bucket.lastSeen) >= staleAfter {
			delete(l.buckets, key)
			removed++
		}
	}
	return removed
}

func (l *ipRateLimiter) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

func (l *ipRateLimiter) limitForCategory(category string) int {
	switch category {
	case "auth":
		return l.authMax
	case "mail":
		return l.mailMax
	default:
		return 0
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	decided     bool
	compressing bool
}

func shouldCompressContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	if ct == "" {
		return true
	}
	switch {
	case strings.HasPrefix(ct, "image/") && ct != "image/svg+xml":
		return false
	case strings.HasPrefix(ct, "video/"), strings.HasPrefix(ct, "audio/"):
		return false
	case ct == "application/zip", ct == "application/gzip", ct == "application/x-gzip", ct == "application/octet-stream", ct == "font/woff", ct == "font/woff2":
		return false
	default:
		return true
	}
}

func (g *gzipResponseWriter) decide(statusCode int, sniff []byte) {
	if g.decided {
		return
	}
	g.decided = true
	if statusCode == http.StatusNoContent || statusCode == http.StatusNotModified || statusCode == http.StatusPartialContent || (statusCode >= 100 && statusCode < 200) {
		return
	}
	headers := g.ResponseWriter.Header()
	if headers.Get("Content-Encoding") != "" || headers.Get("Content-Range") != "" {
		return
	}
	ct := headers.Get("Content-Type")
	if ct == "" && len(sniff) > 0 {
		ct = http.DetectContentType(sniff)
		headers.Set("Content-Type", ct)
	}
	if !shouldCompressContentType(ct) {
		return
	}
	headers.Del("Content-Length")
	headers.Set("Content-Encoding", "gzip")
	headers.Add("Vary", "Accept-Encoding")
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz
	g.compressing = true
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if !g.decided {
		g.decide(code, nil)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.decided {
		g.decide(http.StatusOK, p)
		g.ResponseWriter.WriteHeader(http.StatusOK)
	}
	if g.compressing && g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if g.compressing && g.gz != nil {
		_ = g.gz.Flush()
	}
	if flusher, ok := g.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (g *gzipResponseWriter) Close() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func acceptsGzipEncoding(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return false
	}
	ae := strings.ToLower(r.Header.Get("Accept-Encoding"))
	return strings.Contains(ae, "gzip")
}

func (s *Server) gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzipEncoding(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}

func (s *Server) buildHandler(base http.Handler) http.Handler {
	wrapped := s.rateLimitMiddleware(base)
	wrapped = s.securityHeadersMiddleware(wrapped)
	wrapped = s.gzipMiddleware(wrapped)
	wrapped = s.recoverMiddleware(wrapped)
	wrapped = s.accessLogMiddleware(wrapped)
	return wrapped
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[HTTP] panic recovered: %s %s remote=%s err=%v\n%s", r.Method, r.URL.Path, s.clientIP(r), rec, debug.Stack())
				if recorder, ok := w.(*statusRecorder); ok && recorder.wroteHeader {
					return
				}
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"success": false,
					"message": "服务器内部错误",
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := w.Header()
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("X-Frame-Options", "SAMEORIGIN")
		headers.Set("Referrer-Policy", "same-origin")
		headers.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) accessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		entry := AccessLogEntry{
			Method:   r.Method,
			Path:     r.URL.Path,
			Status:   recorder.status,
			Bytes:    recorder.bytes,
			Duration: time.Since(started),
			RemoteIP: s.clientIP(r),
		}
		if s.Config.AccessLogFunc != nil {
			s.Config.AccessLogFunc(entry)
			return
		}
		if (entry.Path == "/healthz" || isQuietStaticAccessLogPath(entry.Path)) && entry.Status < http.StatusBadRequest {
			return
		}
		log.Printf("[HTTP] %s %s status=%d bytes=%d duration=%s remote=%s",
			entry.Method, entry.Path, entry.Status, entry.Bytes, entry.Duration.Round(time.Millisecond), entry.RemoteIP)
	})
}

func isQuietStaticAccessLogPath(path string) bool {
	if strings.HasPrefix(path, "/avatars/") {
		return true
	}
	lower := strings.ToLower(path)
	for _, ext := range []string{".css", ".js", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".woff", ".woff2", ".ttf"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if category := rateLimitCategoryForRequest(r); category != "" {
			if !s.allowRateLimit(w, r, category) {
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func rateLimitCategoryForRequest(r *http.Request) string {
	if r.Method != http.MethodPost {
		return ""
	}
	switch r.URL.Path {
	case "/api/webLogin", "/api/adminLogin", "/api/admin/setup",
		"/api/admin/totp/begin", "/api/admin/totp/confirm", "/api/admin/totp/disable":
		return "auth"
	case "/api/admin/mail/test", "/api/admin/alert/webhook/test":
		return "mail"
	default:
		return ""
	}
}

func (s *Server) enforceLegacyRateLimit(w http.ResponseWriter, r *http.Request, method string) bool {
	switch method {
	case "regist", "repasswd":
		return s.allowRateLimit(w, r, "mail")
	case "verifyRegist", "verifyCode", "login":
		return s.allowRateLimit(w, r, "auth")
	default:
		return true
	}
}

func (s *Server) allowRateLimit(w http.ResponseWriter, r *http.Request, category string) bool {
	allowed, retryAfter := s.rateLimiter.Allow(category, s.clientIP(r))
	if allowed {
		return true
	}
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"success": false,
		"message": "请求过于频繁，请稍后再试",
	})
	return false
}

func clientIPFromRequest(r *http.Request) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		return host
	}
	if remote != "" {
		return remote
	}
	return "unknown"
}
