package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

type captureRichMailSender struct {
	mu       sync.Mutex
	messages []MailMessage
}

func (s *captureRichMailSender) Send(_ context.Context, to, subject, body string) error {
	return s.SendMessage(context.Background(), MailMessage{To: to, Subject: subject, TextBody: body})
}

func (s *captureRichMailSender) SendMessage(_ context.Context, msg MailMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, msg)
	return nil
}

func TestBuildMultipartMailContainsPlainAndHTMLBase64Parts(t *testing.T) {
	raw := buildMultipartMail("嘎嘣脆", "from@example.test", "to@example.test", "欢迎", "纯文本 123456", "<h1>HTML 123456</h1>")
	for _, expected := range []string{
		"Content-Type: multipart/alternative; boundary=",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Type: text/html; charset=UTF-8",
		"Content-Transfer-Encoding: base64",
	} {
		if !strings.Contains(raw, expected) {
			t.Fatalf("多部分邮件缺少 %q:\n%s", expected, raw)
		}
	}
	encodedHTML := base64.StdEncoding.EncodeToString([]byte("<h1>HTML 123456</h1>"))
	if !strings.Contains(raw, encodedHTML) {
		t.Fatalf("多部分邮件未正确编码 HTML 部分")
	}
}

func TestValidateMailTemplatesJSON(t *testing.T) {
	valid := `{"register":{"mode":"visual","subject":"欢迎注册","brandName":"测试服","accentColor":"#12ab34","title":"验证邮箱","intro":"你好 {{username}}","highlightLabel":"验证码","highlightValue":"{{code}}","footer":"页脚"},"reset":{"mode":"html","subject":"重置密码","html":"<div><b>{{code}}</b></div>"}}`
	normalized, err := validateMailTemplatesJSON(valid)
	if err != nil {
		t.Fatalf("有效 mailTemplates 被拒绝: %v", err)
	}
	if strings.ContainsAny(normalized, "\r\n") {
		t.Fatalf("规范化 JSON 不应包含原始换行: %q", normalized)
	}

	for _, invalid := range []string{
		`{"unknown":{"mode":"visual"}}`,
		`{"register":{"mode":"markdown"}}`,
		`{"register":{"accentColor":"red"}}`,
		`{"register":{"subject":"第一行\n第二行"}}`,
		`not-json`,
	} {
		if _, err := validateMailTemplatesJSON(invalid); err == nil {
			t.Fatalf("无效 mailTemplates 应被拒绝: %s", invalid)
		}
	}
}

func TestMailTemplateDualModeRenderingAndEscaping(t *testing.T) {
	visualMsg := renderMailTemplateEntry(mailSceneRegister, mailTemplateEntry{
		Mode:           mailModeVisual,
		Subject:        "验证 {{username}}",
		BrandName:      "GBC",
		AccentColor:    "#2f6feb",
		Title:          "欢迎加入",
		Intro:          "你好 {{username}}",
		HighlightLabel: "验证码",
		HighlightValue: "{{code}}",
		Footer:         "请妥善保管",
	}, true, map[string]string{
		"username": "<script>alert(1)</script>",
		"code":     "654321",
	})
	if visualMsg.Subject != "验证 <script>alert(1)</script>" {
		t.Fatalf("主题渲染错误: %q", visualMsg.Subject)
	}
	if strings.Contains(visualMsg.HTMLBody, "<script>alert(1)</script>") || !strings.Contains(visualMsg.HTMLBody, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("HTML 渲染未转义变量值: %s", visualMsg.HTMLBody)
	}
	if !strings.Contains(visualMsg.HTMLBody, "654321") {
		t.Fatalf("HTML 渲染缺少验证码")
	}

	htmlMsg := renderMailTemplateEntry(mailSceneStatusOutage, mailTemplateEntry{
		Mode:    mailModeHTML,
		Subject: "告警：{{state}}",
		HTML:    `<section><h2>{{state}}</h2><ul>{{targetsHtml}}</ul></section>`,
	}, true, map[string]string{
		"state":       "全部线路离线",
		"targetsHtml": formatAlertTargetsHTML([]string{"线路A (mc.example.com [SRV -> node1:25575])"}),
	})
	if !strings.Contains(htmlMsg.HTMLBody, "<h2>全部线路离线</h2>") || !strings.Contains(htmlMsg.HTMLBody, "<li>") && !strings.Contains(htmlMsg.HTMLBody, "<li ") {
		t.Fatalf("自定义 HTML 模式渲染失败: %s", htmlMsg.HTMLBody)
	}
	if !strings.Contains(htmlMsg.TextBody, "全部线路离线") || !strings.Contains(htmlMsg.TextBody, "mc.example.com") {
		t.Fatalf("自定义 HTML 模式纯文本降级失败: %q", htmlMsg.TextBody)
	}
}

func TestAdminMailPreviewAndTestEndpoints(t *testing.T) {
	server, db := testServer(t)
	mail := &captureRichMailSender{}
	server.Config.MailSender = mail
	server.adminSessions.Put("mail-admin-session", "admin", time.Now().Add(time.Hour))

	// 保存自定义模板到数据库
	customJSON := `{"register":{"mode":"html","subject":"自定义注册 {{username}}","html":"<p>Code: <strong>{{code}}</strong></p>"}}`
	if err := (store.ConfigStore{DB: db}).Set(context.Background(), "mailTemplates", customJSON); err != nil {
		t.Fatal(err)
	}

	previewReq := httptest.NewRequest(http.MethodPost, "/api/admin/mail/preview", strings.NewReader(`{"scene":"register"}`))
	previewReq.Header.Set("X-Admin-Session", "mail-admin-session")
	previewReq.Header.Set("Content-Type", "application/json")
	previewResp := httptest.NewRecorder()
	server.ServeHTTP(previewResp, previewReq)
	if previewResp.Code != http.StatusOK {
		t.Fatalf("预览接口失败: %d %s", previewResp.Code, previewResp.Body.String())
	}
	var previewResult struct {
		Success    bool   `json:"success"`
		Subject    string `json:"subject"`
		HTML       string `json:"html"`
		VisualHTML string `json:"visualHtml"`
	}
	if err := json.Unmarshal(previewResp.Body.Bytes(), &previewResult); err != nil {
		t.Fatal(err)
	}
	if !previewResult.Success || !strings.Contains(previewResult.Subject, "Steve") || !strings.Contains(previewResult.HTML, "<strong>482916</strong>") || !strings.Contains(previewResult.VisualHTML, "{{code}}") {
		t.Fatalf("预览输出不符合预期: %+v", previewResult)
	}

	testReq := httptest.NewRequest(http.MethodPost, "/api/admin/mail/test", strings.NewReader(`{"to":"ops@example.test","scene":"register"}`))
	testReq.Header.Set("X-Admin-Session", "mail-admin-session")
	testReq.Header.Set("Content-Type", "application/json")
	testResp := httptest.NewRecorder()
	server.ServeHTTP(testResp, testReq)
	if testResp.Code != http.StatusOK {
		t.Fatalf("测试发信接口失败: %d %s", testResp.Code, testResp.Body.String())
	}
	mail.mu.Lock()
	defer mail.mu.Unlock()
	if len(mail.messages) != 1 || mail.messages[0].To != "ops@example.test" || !strings.Contains(mail.messages[0].HTMLBody, "<strong>482916</strong>") {
		t.Fatalf("测试发信内容错误: %+v", mail.messages)
	}
}
