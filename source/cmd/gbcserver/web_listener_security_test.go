package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSEC01HTTPSRedirectHandlerHostAndPathValidation(t *testing.T) {
	// 1. 未配置规范主机时，严格校验 r.Host，拒绝非法 Host 头
	handler := newHTTPSRedirectHandler("443", "")
	for _, badHost := range []string{"", "evil.com@good.com", "evil.com/path", `evil.com\path`, "evil.com:99999", "bad host"} {
		req := httptest.NewRequest(http.MethodGet, "http://example.com/login", nil)
		req.Host = badHost
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法 Host %q 应返回 400，实际 %d Location=%q", badHost, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 2. 协议相对路径 //evil.com 不得形成开放重定向
	reqRel := httptest.NewRequest(http.MethodGet, "http://mc.example.com//evil.com/phish", nil)
	reqRel.Host = "mc.example.com"
	reqRel.RequestURI = "//evil.com/phish"
	recRel := httptest.NewRecorder()
	handler.ServeHTTP(recRel, reqRel)
	if recRel.Code != http.StatusPermanentRedirect {
		t.Fatalf("合法 Host 应返回 308，实际 %d", recRel.Code)
	}
	if got := recRel.Header().Get("Location"); got != "https://mc.example.com/evil.com/phish" {
		t.Fatalf("协议相对路径未正确规范化，Location=%q", got)
	}

	// 3. 配置规范主机后，强制忽略客户端伪造的 Host 头
	canonicalHandler := newHTTPSRedirectHandler("8443", "canonical.example.com")
	reqSpoof := httptest.NewRequest(http.MethodGet, "http://attacker.example.com/admin?x=1", nil)
	reqSpoof.Host = "attacker.example.com"
	recSpoof := httptest.NewRecorder()
	canonicalHandler.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusPermanentRedirect {
		t.Fatalf("规范主机重定向应返回 308，实际 %d", recSpoof.Code)
	}
	if got := recSpoof.Header().Get("Location"); got != "https://canonical.example.com:8443/admin?x=1" {
		t.Fatalf("应优先使用规范主机跳转，实际 Location=%q", got)
	}
}
