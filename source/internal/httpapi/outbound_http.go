package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func isConfiguredEnvProxyAddress(address string) bool {
	targetHost, targetPort, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil || targetHost == "" || targetPort == "" {
		return false
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		parsed, parseErr := url.Parse(raw)
		if parseErr != nil || parsed.Host == "" {
			continue
		}
		proxyHost := parsed.Hostname()
		proxyPort := parsed.Port()
		if proxyPort == "" {
			if strings.EqualFold(parsed.Scheme, "https") {
				proxyPort = "443"
			} else {
				proxyPort = "80"
			}
		}
		if strings.EqualFold(proxyHost, targetHost) && proxyPort == targetPort {
			return true
		}
	}
	return false
}

func newSafeOutboundDialContext(allowPrivate bool, blockedMessage string) func(ctx context.Context, network, address string) (net.Conn, error) {
	if blockedMessage == "" {
		blockedMessage = "已拦截私网或本机外连目标"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return func(dialCtx context.Context, network, address string) (net.Conn, error) {
		if allowPrivate || isConfiguredEnvProxyAddress(address) {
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
		for _, ip := range ips {
			if isPrivateOrLocalIP(ip) {
				return nil, errors.New(blockedMessage)
			}
		}
		return dialer.DialContext(dialCtx, network, net.JoinHostPort(ips[0].String(), port))
	}
}

func newSafeOutboundTransport(allowPrivate bool, blockedMessage string) *http.Transport {
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
		DialContext:         newSafeOutboundDialContext(allowPrivate, blockedMessage),
	}
}

func newSafeOutboundHTTPClient(timeout time.Duration, allowPrivate bool, blockedMessage string) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: newSafeOutboundTransport(allowPrivate, blockedMessage),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
