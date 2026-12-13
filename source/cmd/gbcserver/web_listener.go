package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func validateWebListenAddress(address string) error {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return fmt.Errorf("监听地址必须使用 IP:端口 格式: %w", err)
	}
	if net.ParseIP(host) == nil {
		return errors.New("监听地址必须使用 IP 字面值，可指定 0.0.0.0 监听所有网卡")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("监听端口必须在 1–65535 之间")
	}
	return nil
}

func validateOptionalWebListenAddress(address string) error {
	if strings.TrimSpace(address) == "" {
		return nil
	}
	return validateWebListenAddress(address)
}

func serveWebListeners(ctx context.Context, handler http.Handler, httpAddress, httpsAddress string, certificate *tls.Certificate) error {
	return serveWebListenersWithOptions(ctx, handler, httpAddress, httpsAddress, certificate, false, nil)
}

func serveWebListenersWithReady(ctx context.Context, handler http.Handler, httpAddress, httpsAddress string, certificate *tls.Certificate, ready chan<- string) error {
	return serveWebListenersWithOptions(ctx, handler, httpAddress, httpsAddress, certificate, false, ready)
}

func serveWebListenersWithOptions(ctx context.Context, handler http.Handler, httpAddress, httpsAddress string, certificate *tls.Certificate, redirectHTTPS bool, ready chan<- string) error {
	httpAddress = strings.TrimSpace(httpAddress)
	httpsAddress = strings.TrimSpace(httpsAddress)
	if httpAddress == "" && certificate == nil {
		return errors.New("已关闭明文 HTTP（httpPort=0），但未配置有效 TLS 证书，无法启动任何 Web listener")
	}

	var servers []*http.Server
	var listeners []net.Listener
	var httpListener net.Listener
	var tlsListener net.Listener
	var httpsPort string

	if certificate != nil {
		httpsListener, err := net.Listen("tcp", httpsAddress)
		if err != nil {
			return fmt.Errorf("启动 HTTPS listener 失败: %w", err)
		}
		if _, portText, splitErr := net.SplitHostPort(httpsListener.Addr().String()); splitErr == nil {
			httpsPort = portText
		}
		tlsListener = tls.NewListener(httpsListener, &tls.Config{
			Certificates: []tls.Certificate{*certificate},
			MinVersion:   tls.VersionTLS12,
			NextProtos:   []string{"h2", "http/1.1"},
		})
	}

	if httpAddress != "" {
		var err error
		httpListener, err = net.Listen("tcp", httpAddress)
		if err != nil {
			if tlsListener != nil {
				_ = tlsListener.Close()
			}
			return fmt.Errorf("启动 HTTP listener 失败: %w", err)
		}
		httpHandler := handler
		if certificate != nil && redirectHTTPS {
			httpHandler = newHTTPSRedirectHandler(httpsPort)
		}
		servers = append(servers, newWebHTTPServer(httpAddress, httpHandler))
		listeners = append(listeners, httpListener)
	}

	if tlsListener != nil {
		servers = append(servers, newWebHTTPServer(httpsAddress, handler))
		listeners = append(listeners, tlsListener)
	}

	if httpListener != nil {
		cliFprintln(os.Stdout, "Web 服务已启动：HTTP://"+httpListener.Addr().String())
	}
	if tlsListener != nil {
		cliFprintln(os.Stdout, "Web 服务已启动：HTTPS://"+tlsListener.Addr().String())
	}
	results := make(chan error, len(servers))
	for index := range servers {
		server, listener := servers[index], listeners[index]
		go func() { results <- server.Serve(listener) }()
	}
	if ready != nil {
		ready <- "Web"
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-results:
		if serveErr == nil || errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = errors.New("listener 意外停止")
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var shutdownErrors []error
	for _, server := range servers {
		if err := server.Shutdown(shutdownCtx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if serveErr != nil {
		return errors.Join(serveErr, errors.Join(shutdownErrors...))
	}
	return errors.Join(shutdownErrors...)
}

func newHTTPSRedirectHandler(httpsPort string) http.Handler {
	httpsPort = strings.TrimSpace(httpsPort)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.TrimSpace(r.Host)
		if splitHost, _, err := net.SplitHostPort(host); err == nil {
			host = splitHost
		}
		host = strings.Trim(host, "[]")
		if host == "" {
			host = "127.0.0.1"
		}
		targetHost := host
		if httpsPort != "" && httpsPort != "443" {
			targetHost = net.JoinHostPort(host, httpsPort)
		} else if strings.Contains(host, ":") {
			targetHost = "[" + host + "]"
		}
		requestURI := r.URL.RequestURI()
		if !strings.HasPrefix(requestURI, "/") {
			requestURI = "/" + requestURI
		}
		http.Redirect(w, r, "https://"+targetHost+requestURI, http.StatusPermanentRedirect)
	})
}

func newWebHTTPServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 * 1024,
	}
}
