package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestValidateWebListenAddressAllowsAllInterfaces(t *testing.T) {
	for _, address := range []string{"0.0.0.0:80", "[::]:443", "127.0.0.1:18080"} {
		if err := validateWebListenAddress(address); err != nil {
			t.Errorf("应接受 Web 监听地址 %q: %v", address, err)
		}
	}
	for _, address := range []string{"localhost:80", "0.0.0.0:0", "127.0.0.1:65536"} {
		if err := validateWebListenAddress(address); err == nil {
			t.Errorf("应拒绝 Web 监听地址 %q", address)
		}
	}
}

func TestServeWebListenersRunsHTTPWithoutCertificate(t *testing.T) {
	httpAddress := reserveTCPAddress(t)
	httpsAddress := reserveTCPAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := startTestWebListener(t, ctx, httpAddress, httpsAddress, nil)

	assertWebResponse(t, newTestHTTPClient(nil), "http://"+httpAddress)
	listener, err := net.Listen("tcp", httpsAddress)
	if err != nil {
		t.Fatalf("没有证书时不应绑定 HTTPS 地址 %s: %v", httpsAddress, err)
	}
	_ = listener.Close()

	cancel()
	assertWebListenerStopped(t, done)
}

func TestServeWebListenersRunsHTTPAndHTTPSWithCertificate(t *testing.T) {
	httpAddress := reserveTCPAddress(t)
	httpsAddress := reserveTCPAddress(t)
	certificate, roots := testWebCertificate(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := startTestWebListener(t, ctx, httpAddress, httpsAddress, &certificate)

	assertWebResponse(t, &http.Client{Timeout: time.Second}, "http://"+httpAddress)
	_, port, err := net.SplitHostPort(httpsAddress)
	if err != nil {
		t.Fatal(err)
	}
	client := newTestHTTPClient(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots})
	assertWebResponse(t, client, "https://localhost:"+port)

	cancel()
	assertWebListenerStopped(t, done)
}

func startTestWebListener(t *testing.T, ctx context.Context, httpAddress, httpsAddress string, certificate *tls.Certificate) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("web-ready"))
	})
	go func() {
		done <- serveWebListeners(ctx, handler, httpAddress, httpsAddress, certificate)
	}()
	return done
}

func assertWebResponse(t *testing.T, client *http.Client, address string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(address)
		if err == nil {
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr == nil && strings.TrimSpace(string(body)) == "web-ready" {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Web listener 未响应: %s", address)
}

func newTestHTTPClient(tlsConfig *tls.Config) *http.Client {
	return &http.Client{
		Timeout: time.Second,
		Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: tlsConfig,
		},
	}
}

func assertWebListenerStopped(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Web listener 关闭失败: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Web listener 未在超时内关闭")
	}
}

func reserveTCPAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func testWebCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		DNSNames:              []string{"localhost"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	if len(certificate.Certificate) != 1 {
		t.Fatalf("测试证书链长度不正确: %d", len(certificate.Certificate))
	}
	return certificate, roots
}

func TestServeWebListenersHTTPSRedirect308(t *testing.T) {
	httpAddress := reserveTCPAddress(t)
	httpsAddress := reserveTCPAddress(t)
	certificate, roots := testWebCertificate(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("web-ready"))
	})
	go func() {
		done <- serveWebListenersWithOptions(ctx, handler, httpAddress, httpsAddress, &certificate, true, ready)
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("listener 提前退出: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("等待 listener 就绪超时")
	}

	_, httpsPort, err := net.SplitHostPort(httpsAddress)
	if err != nil {
		t.Fatal(err)
	}
	noRedirectClient := &http.Client{
		Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := noRedirectClient.Get("http://" + httpAddress + "/admin?tab=config&lang=zh")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("开启 httpRedirectHTTPS 后应返回 308，实际 %d", resp.StatusCode)
	}
	wantLocation := "https://127.0.0.1:" + httpsPort + "/admin?tab=config&lang=zh"
	if got := resp.Header.Get("Location"); got != wantLocation {
		t.Fatalf("308 Location 应为 %q，实际 %q", wantLocation, got)
	}

	tlsClient := newTestHTTPClient(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots})
	assertWebResponse(t, tlsClient, "https://localhost:"+httpsPort)

	cancel()
	assertWebListenerStopped(t, done)
}

func TestServeWebListenersHTTPSOnlyAndNoCertError(t *testing.T) {
	// 1. httpAddress 为空且无证书应立即报错
	err := serveWebListenersWithOptions(context.Background(), http.NotFoundHandler(), "", "127.0.0.1:0", nil, false, nil)
	if err == nil {
		t.Fatal("httpPort=0 且无有效 TLS 证书时应返回明确错误")
	}

	// 2. httpAddress 为空且有证书时仅监听 HTTPS
	httpsAddress := reserveTCPAddress(t)
	certificate, roots := testWebCertificate(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("web-ready"))
	})
	go func() {
		done <- serveWebListenersWithOptions(ctx, handler, "", httpsAddress, &certificate, false, ready)
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("HTTPS-only listener 提前退出: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("等待 HTTPS-only listener 就绪超时")
	}
	_, httpsPort, err := net.SplitHostPort(httpsAddress)
	if err != nil {
		t.Fatal(err)
	}
	tlsClient := newTestHTTPClient(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots})
	assertWebResponse(t, tlsClient, "https://localhost:"+httpsPort)

	cancel()
	assertWebListenerStopped(t, done)
}

func TestWebURLFromDataDirFallsBackToHTTPSWhenHTTPDisabled(t *testing.T) {
	dataDir := t.TempDir()
	resolved, _, err := bootstrapDeployment(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeDatabaseConfigValue(resolved, "httpPort", "0"); err != nil {
		t.Fatal(err)
	}
	if err := writeDatabaseConfigValue(resolved, "httpsPort", "8443"); err != nil {
		t.Fatal(err)
	}
	if got := webURLFromDataDir(resolved); got != "https://127.0.0.1:8443/" {
		t.Fatalf("httpPort=0 时应回退到 HTTPS 地址，实际 %q", got)
	}
}
