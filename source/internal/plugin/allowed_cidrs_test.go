package plugin

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseAllowedCIDRsAndSourceAllowlist(t *testing.T) {
	if prefixes, err := ParseAllowedCIDRs(""); err != nil || len(prefixes) != 0 {
		t.Fatalf("空配置应返回空列表: prefixes=%v err=%v", prefixes, err)
	}
	if _, err := ParseAllowedCIDRs("not-an-ip"); err == nil {
		t.Fatal("非法 IP/CIDR 应返回错误")
	}

	prefixes, err := ParseAllowedCIDRs("10.20.0.0/24, 127.0.0.1")
	if err != nil {
		t.Fatalf("合法白名单解析失败: %v", err)
	}
	h := &Handler{AllowedPrefixes: prefixes}

	check := func(remoteAddr, xff string) bool {
		req := httptest.NewRequest(http.MethodPost, "http://plugin.local/check/Player_1", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		return h.allowedSource(req)
	}

	if !check("10.20.0.15:23456", "") {
		t.Fatal("命中白名单 CIDR 的私网 IP 应放行")
	}
	if !check("127.0.0.1:23456", "") {
		t.Fatal("命中白名单单 IP 的回环地址应放行")
	}
	if check("192.168.1.50:23456", "10.20.0.15") {
		t.Fatal("未命中白名单的其他私网 IP 即使伪造 X-Forwarded-For 也应拦截")
	}
	if check("203.0.113.10:23456", "10.20.0.15") {
		t.Fatal("公网 IP 应拦截")
	}
}
