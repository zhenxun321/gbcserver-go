package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

func newSafeOutboundDialContext(allowPrivate bool, blockedMessage string) func(ctx context.Context, network, address string) (net.Conn, error) {
	if blockedMessage == "" {
		blockedMessage = "已拦截私网或本机外连目标"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return func(dialCtx context.Context, network, address string) (net.Conn, error) {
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
