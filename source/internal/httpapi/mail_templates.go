package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	mailSceneRegister       = "register"
	mailSceneReset          = "reset"
	mailSceneStatusOutage   = "statusOutage"
	mailSceneStatusRecovery = "statusRecovery"

	mailModeVisual = "visual"
	mailModeHTML   = "html"

	maxMailTemplatesJSONBytes = 256 * 1024
	maxSingleMailHTMLBytes    = 64 * 1024
)

var (
	mailHexColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	htmlTagPattern      = regexp.MustCompile(`<[^>]+>`)
	htmlStyleScriptRe   = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
)

// mailTemplateEntry 描述单个邮件场景的双模式配置（可视化基础配置 / 自定义 HTML 源码）。
// mailTemplateEntry defines visual and custom HTML settings for one email scene.
type mailTemplateEntry struct {
	Mode           string `json:"mode"`
	Subject        string `json:"subject"`
	BrandName      string `json:"brandName"`
	AccentColor    string `json:"accentColor"`
	Title          string `json:"title"`
	Intro          string `json:"intro"`
	HighlightLabel string `json:"highlightLabel"`
	HighlightValue string `json:"highlightValue"`
	Footer         string `json:"footer"`
	HTML           string `json:"html"`
}

func isValidMailScene(scene string) bool {
	switch scene {
	case mailSceneRegister, mailSceneReset, mailSceneStatusOutage, mailSceneStatusRecovery:
		return true
	default:
		return false
	}
}

func defaultMailTemplates() map[string]mailTemplateEntry {
	return map[string]mailTemplateEntry{
		mailSceneRegister: {
			Mode:           mailModeVisual,
			Subject:        "邮箱验证",
			BrandName:      "嘎嘣脆综合管理系统",
			AccentColor:    "#2f6feb",
			Title:          "注册邮箱验证",
			Intro:          "你好 {{username}}，你正在注册新账号。请在 {{expiresMinutes}} 分钟内输入下方验证码完成验证：",
			HighlightLabel: "邮箱验证码",
			HighlightValue: "{{code}}",
			Footer:         "如非本人操作，请忽略此邮件。本邮件由系统自动发送，请勿直接回复。",
			HTML:           "",
		},
		mailSceneReset: {
			Mode:           mailModeVisual,
			Subject:        "密码修改验证码",
			BrandName:      "嘎嘣脆综合管理系统",
			AccentColor:    "#d97706",
			Title:          "重置账号密码",
			Intro:          "你好 {{username}}，我们收到了你的密码修改请求。请在 {{expiresMinutes}} 分钟内输入下方验证码确认修改：",
			HighlightLabel: "密码修改验证码",
			HighlightValue: "{{code}}",
			Footer:         "如果这不是你本人的操作，请立即检查账号安全并忽略此邮件。",
			HTML:           "",
		},
		mailSceneStatusOutage: {
			Mode:           mailModeVisual,
			Subject:        "线路告警：全部线路离线",
			BrandName:      "嘎嘣脆状态监控",
			AccentColor:    "#dc2626",
			Title:          "全部线路已离线",
			Intro:          "监控检测到所有已配置线路均处于离线状态，请尽快排查服务器或网络连接。",
			HighlightLabel: "离线开始时间",
			HighlightValue: "{{outageStartedAt}}",
			Footer:         "此告警由状态监控系统自动触发，发送时间：{{time}}。",
			HTML:           "",
		},
		mailSceneStatusRecovery: {
			Mode:           mailModeVisual,
			Subject:        "线路恢复：服务状态正常",
			BrandName:      "嘎嘣脆状态监控",
			AccentColor:    "#16a34a",
			Title:          "线路状态已恢复",
			Intro:          "监控检测到服务线路已恢复在线状态，系统运行恢复正常。",
			HighlightLabel: "故障开始时间",
			HighlightValue: "{{outageStartedAt}}",
			Footer:         "恢复确认时间：{{recoveredAt}}。此通知由状态监控系统自动发送。",
			HTML:           "",
		},
	}
}

func validateMailTemplateEntry(scene string, entry mailTemplateEntry) (mailTemplateEntry, error) {
	mode := strings.ToLower(strings.TrimSpace(entry.Mode))
	if mode == "" {
		mode = mailModeVisual
	}
	if mode != mailModeVisual && mode != mailModeHTML {
		return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s 的模式无效，必须是 visual 或 html", scene)
	}
	entry.Mode = mode
	entry.Subject = strings.TrimSpace(entry.Subject)
	entry.BrandName = strings.TrimSpace(entry.BrandName)
	entry.AccentColor = strings.TrimSpace(entry.AccentColor)
	entry.Title = strings.TrimSpace(entry.Title)
	entry.HighlightLabel = strings.TrimSpace(entry.HighlightLabel)
	entry.HighlightValue = strings.TrimSpace(entry.HighlightValue)
	entry.Intro = strings.TrimSpace(entry.Intro)
	entry.Footer = strings.TrimSpace(entry.Footer)

	for name, value := range map[string]string{
		"subject":        entry.Subject,
		"brandName":      entry.BrandName,
		"title":          entry.Title,
		"highlightLabel": entry.HighlightLabel,
		"highlightValue": entry.HighlightValue,
	} {
		if strings.ContainsAny(value, "\r\n") {
			return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s.%s 不能包含换行", scene, name)
		}
		if len([]rune(value)) > 200 {
			return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s.%s 长度不能超过 200 字符", scene, name)
		}
	}
	if entry.AccentColor != "" && !mailHexColorPattern.MatchString(entry.AccentColor) {
		return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s 的主题色必须是 #RRGGBB 格式", scene)
	}
	if len([]rune(entry.Intro)) > 2000 || len([]rune(entry.Footer)) > 2000 {
		return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s 的说明或页脚不能超过 2000 字符", scene)
	}
	if len(entry.HTML) > maxSingleMailHTMLBytes {
		return mailTemplateEntry{}, fmt.Errorf("邮件模板 %s 的自定义 HTML 不能超过 64 KiB", scene)
	}
	return entry, nil
}

func validateMailTemplatesJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > maxMailTemplatesJSONBytes {
		return "", errors.New("邮件模板配置总大小不能超过 256 KiB")
	}
	var parsed map[string]mailTemplateEntry
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", fmt.Errorf("mailTemplates 必须是有效的 JSON 对象: %w", err)
	}
	normalized := make(map[string]mailTemplateEntry, len(parsed))
	for scene, entry := range parsed {
		if !isValidMailScene(scene) {
			return "", fmt.Errorf("不支持的邮件模板场景: %q", scene)
		}
		cleanEntry, err := validateMailTemplateEntry(scene, entry)
		if err != nil {
			return "", err
		}
		normalized[scene] = cleanEntry
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("编码邮件模板失败: %w", err)
	}
	return string(encoded), nil
}

func mergeMailTemplateEntry(scene string, custom mailTemplateEntry) mailTemplateEntry {
	defaults := defaultMailTemplates()[scene]
	merged := defaults
	if custom.Mode == mailModeHTML || custom.Mode == mailModeVisual {
		merged.Mode = custom.Mode
	}
	if strings.TrimSpace(custom.Subject) != "" {
		merged.Subject = strings.TrimSpace(custom.Subject)
	}
	if strings.TrimSpace(custom.BrandName) != "" {
		merged.BrandName = strings.TrimSpace(custom.BrandName)
	}
	if mailHexColorPattern.MatchString(strings.TrimSpace(custom.AccentColor)) {
		merged.AccentColor = strings.TrimSpace(custom.AccentColor)
	}
	if strings.TrimSpace(custom.Title) != "" {
		merged.Title = strings.TrimSpace(custom.Title)
	}
	if strings.TrimSpace(custom.Intro) != "" {
		merged.Intro = strings.TrimSpace(custom.Intro)
	}
	if strings.TrimSpace(custom.HighlightLabel) != "" {
		merged.HighlightLabel = strings.TrimSpace(custom.HighlightLabel)
	}
	if strings.TrimSpace(custom.HighlightValue) != "" {
		merged.HighlightValue = strings.TrimSpace(custom.HighlightValue)
	}
	if strings.TrimSpace(custom.Footer) != "" {
		merged.Footer = strings.TrimSpace(custom.Footer)
	}
	merged.HTML = custom.HTML
	return merged
}

func (s *Server) loadMailTemplateEntry(ctx context.Context, scene string) (mailTemplateEntry, bool) {
	defaults := defaultMailTemplates()[scene]
	if s.DB == nil {
		return defaults, false
	}
	raw, exists, err := s.configStore.Get(ctx, "mailTemplates")
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return defaults, false
	}
	var parsed map[string]mailTemplateEntry
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return defaults, false
	}
	custom, ok := parsed[scene]
	if !ok {
		return defaults, false
	}
	return mergeMailTemplateEntry(scene, custom), true
}

func formatAlertTargetsText(lines []string) string {
	if len(lines) == 0 {
		return "- 无"
	}
	var builder strings.Builder
	for index, line := range lines {
		if index > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString("- ")
		builder.WriteString(line)
	}
	return builder.String()
}

func formatAlertTargetsHTML(lines []string) string {
	if len(lines) == 0 {
		return `<li style="padding:4px 0;color:#475569;">无检测线路</li>`
	}
	var builder strings.Builder
	for _, line := range lines {
		builder.WriteString(`<li style="padding:4px 0;color:#1e293b;font-family:Consolas,Menlo,monospace;font-size:13px;">`)
		builder.WriteString(html.EscapeString(line))
		builder.WriteString(`</li>`)
	}
	return builder.String()
}

func renderVisualMailHTML(scene string, entry mailTemplateEntry, includeTargetsPlaceholder bool) string {
	accent := entry.AccentColor
	if !mailHexColorPattern.MatchString(accent) {
		accent = "#2f6feb"
	}
	brandHTML := html.EscapeString(entry.BrandName)
	titleHTML := html.EscapeString(entry.Title)
	introHTML := strings.ReplaceAll(html.EscapeString(entry.Intro), "\n", "<br>")
	highlightLabelHTML := html.EscapeString(entry.HighlightLabel)
	highlightValueHTML := html.EscapeString(entry.HighlightValue)
	footerHTML := strings.ReplaceAll(html.EscapeString(entry.Footer), "\n", "<br>")

	valueStyle := fmt.Sprintf("margin:8px 0 0;font-size:28px;font-weight:700;letter-spacing:4px;color:%s;font-family:Consolas,Menlo,monospace;word-break:break-all;", accent)
	if scene == mailSceneStatusOutage || scene == mailSceneStatusRecovery {
		valueStyle = fmt.Sprintf("margin:8px 0 0;font-size:16px;font-weight:700;color:%s;font-family:Consolas,Menlo,monospace;word-break:break-all;", accent)
	}

	targetsBlock := ""
	if includeTargetsPlaceholder && (scene == mailSceneStatusOutage || scene == mailSceneStatusRecovery) {
		targetsBlock = `
            <div style="margin:20px 0 0;padding:16px 18px;border:1px solid #e2e8f0;border-radius:10px;background-color:#f8fafc;">
              <div style="font-size:12px;font-weight:600;color:#64748b;margin-bottom:8px;">检测线路</div>
              <ul style="margin:0;padding-left:18px;">{{targetsHtml}}</ul>
            </div>`
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>%s</title>
</head>
<body style="margin:0;padding:24px 12px;background-color:#f1f5f9;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif;color:#0f172a;">
  <table role="presentation" cellpadding="0" cellspacing="0" width="100%%" style="max-width:560px;margin:0 auto;background-color:#ffffff;border-radius:14px;border:1px solid #e2e8f0;overflow:hidden;box-shadow:0 8px 24px rgba(15,23,42,0.06);">
    <tr>
      <td style="padding:22px 28px;background-color:%s;color:#ffffff;">
        <div style="font-size:12px;letter-spacing:1px;opacity:0.9;margin-bottom:6px;">%s</div>
        <h1 style="margin:0;font-size:21px;line-height:1.35;font-weight:700;color:#ffffff;">%s</h1>
      </td>
    </tr>
    <tr>
      <td style="padding:26px 28px;">
        <p style="margin:0 0 18px;font-size:14px;line-height:1.75;color:#334155;">%s</p>
        <div style="padding:18px 20px;border-radius:10px;background-color:#f8fafc;border:1px solid #e2e8f0;text-align:center;">
          <div style="font-size:12px;font-weight:600;color:#64748b;">%s</div>
          <div style="%s">%s</div>
        </div>%s
      </td>
    </tr>
    <tr>
      <td style="padding:16px 28px 22px;border-top:1px solid #f1f5f9;font-size:12px;line-height:1.65;color:#64748b;">
        %s
      </td>
    </tr>
  </table>
</body>
</html>`, titleHTML, accent, brandHTML, titleHTML, introHTML, highlightLabelHTML, valueStyle, highlightValueHTML, targetsBlock, footerHTML)
}

func replaceMailVars(template string, vars map[string]string, escapeHTML bool) string {
	if template == "" || len(vars) == 0 {
		return template
	}
	pairs := make([]string, 0, len(vars)*2)
	for key, value := range vars {
		placeholder := "{{" + key + "}}"
		if escapeHTML && key != "targetsHtml" {
			pairs = append(pairs, placeholder, html.EscapeString(value))
		} else {
			pairs = append(pairs, placeholder, value)
		}
	}
	return strings.NewReplacer(pairs...).Replace(template)
}

func stripHTMLTags(input string) string {
	cleaned := htmlStyleScriptRe.ReplaceAllString(input, " ")
	cleaned = strings.NewReplacer("<br>", "\n", "<br/>", "\n", "<br />", "\n", "</p>", "\n", "</div>", "\n", "</li>", "\n", "</tr>", "\n").Replace(cleaned)
	cleaned = htmlTagPattern.ReplaceAllString(cleaned, "")
	cleaned = html.UnescapeString(cleaned)
	lines := strings.Split(cleaned, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func renderMailTemplateEntry(scene string, entry mailTemplateEntry, customized bool, rawVars map[string]string) MailMessage {
	merged := mergeMailTemplateEntry(scene, entry)
	now := time.Now()
	vars := make(map[string]string, len(rawVars)+2)
	for key, value := range rawVars {
		vars[key] = value
	}
	if _, ok := vars["time"]; !ok {
		vars["time"] = now.Format("2006-01-02 15:04:05")
	}
	if _, ok := vars["year"]; !ok {
		vars["year"] = strconv.Itoa(now.Year())
	}

	subject := sanitizeMailHeaderText(replaceMailVars(merged.Subject, vars, false))
	if subject == "" {
		subject = defaultMailTemplates()[scene].Subject
	}

	var htmlBody string
	var textBody string
	if merged.Mode == mailModeHTML && strings.TrimSpace(merged.HTML) != "" {
		htmlBody = replaceMailVars(merged.HTML, vars, true)
		textBody = stripHTMLTags(htmlBody)
	} else {
		htmlTemplate := renderVisualMailHTML(scene, merged, true)
		htmlBody = replaceMailVars(htmlTemplate, vars, true)
		switch scene {
		case mailSceneRegister, mailSceneReset:
			if !customized && vars["code"] != "" {
				// 保持历史纯文本格式与既有单元测试完全一致。
				textBody = fmt.Sprintf("验证码：%s", vars["code"])
			} else {
				textBody = fmt.Sprintf("%s\n%s：%s\n%s",
					replaceMailVars(merged.Intro, vars, false),
					replaceMailVars(merged.HighlightLabel, vars, false),
					replaceMailVars(merged.HighlightValue, vars, false),
					replaceMailVars(merged.Footer, vars, false),
				)
			}
		case mailSceneStatusOutage, mailSceneStatusRecovery:
			textBody = fmt.Sprintf("%s\n离线开始时间：%s\n检测线路：\n%s",
				vars["state"], vars["outageStartedAt"], vars["targetsText"])
		default:
			textBody = stripHTMLTags(htmlBody)
		}
	}
	return MailMessage{
		Subject:  subject,
		TextBody: textBody,
		HTMLBody: htmlBody,
	}
}

func (s *Server) renderMailForScene(ctx context.Context, scene string, vars map[string]string) MailMessage {
	entry, customized := s.loadMailTemplateEntry(ctx, scene)
	return renderMailTemplateEntry(scene, entry, customized, vars)
}

func (s *Server) sendMail(ctx context.Context, msg MailMessage) error {
	sender, err := s.resolveLiveMailSender(ctx)
	if err != nil {
		return err
	}
	if rich, ok := sender.(RichMailSender); ok {
		return rich.SendMessage(ctx, msg)
	}
	return sender.Send(ctx, msg.To, msg.Subject, msg.TextBody)
}

func sampleVarsForMailScene(scene string) map[string]string {
	now := time.Now()
	targets := []string{
		"电信线路 (mc.example.com [SRV -> node1.example.com:25575])",
		"直连线路 (v4.example.com:25565)",
	}
	switch scene {
	case mailSceneRegister:
		return map[string]string{
			"username":       "Steve",
			"email":          "steve@example.com",
			"code":           "482916",
			"expiresMinutes": "5",
			"time":           now.Format("2006-01-02 15:04:05"),
			"year":           strconv.Itoa(now.Year()),
		}
	case mailSceneReset:
		return map[string]string{
			"username":       "Alex",
			"email":          "alex@example.com",
			"code":           "930417",
			"expiresMinutes": "5",
			"time":           now.Format("2006-01-02 15:04:05"),
			"year":           strconv.Itoa(now.Year()),
		}
	case mailSceneStatusOutage:
		return map[string]string{
			"state":           "全部线路离线",
			"outageStartedAt": now.Add(-3 * time.Minute).Format(time.RFC3339),
			"recoveredAt":     "",
			"targetsText":     formatAlertTargetsText(targets),
			"targetsHtml":     formatAlertTargetsHTML(targets),
			"time":            now.Format("2006-01-02 15:04:05"),
			"year":            strconv.Itoa(now.Year()),
		}
	default:
		return map[string]string{
			"state":           "线路状态已恢复",
			"outageStartedAt": now.Add(-8 * time.Minute).Format(time.RFC3339),
			"recoveredAt":     now.Format(time.RFC3339),
			"targetsText":     formatAlertTargetsText(targets),
			"targetsHtml":     formatAlertTargetsHTML(targets),
			"time":            now.Format("2006-01-02 15:04:05"),
			"year":            strconv.Itoa(now.Year()),
		}
	}
}

func (s *Server) handleAdminMailPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.adminSessions.Get(r.Header.Get("X-Admin-Session")); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
		return
	}
	var input struct {
		Scene    string             `json:"scene"`
		Template *mailTemplateEntry `json:"template"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	if !isValidMailScene(input.Scene) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "邮件场景无效"})
		return
	}
	var entry mailTemplateEntry
	customized := false
	if input.Template != nil {
		validated, err := validateMailTemplateEntry(input.Scene, *input.Template)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		entry = mergeMailTemplateEntry(input.Scene, validated)
		customized = true
	} else {
		entry, customized = s.loadMailTemplateEntry(r.Context(), input.Scene)
	}
	rendered := renderMailTemplateEntry(input.Scene, entry, customized, sampleVarsForMailScene(input.Scene))
	visualSourceHTML := renderVisualMailHTML(input.Scene, entry, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"subject":    rendered.Subject,
		"html":       rendered.HTMLBody,
		"text":       rendered.TextBody,
		"visualHtml": visualSourceHTML,
	})
}

func (s *Server) resolveLiveMailSender(ctx context.Context) (MailSender, error) {
	if !s.isMailEnabled(ctx) {
		return nil, errors.New("SMTP 邮件服务未启用，请先开启 SMTP 开关并保存配置")
	}
	if s.DB != nil {
		host, _, _ := s.configStore.Get(ctx, "mailHost")
		fromAddr, _, _ := s.configStore.Get(ctx, "mailFromAddress")
		host = strings.TrimSpace(host)
		fromAddr = strings.TrimSpace(fromAddr)
		if host != "" && fromAddr != "" {
			portStr, _, _ := s.configStore.Get(ctx, "mailPort")
			port, err := strconv.Atoi(strings.TrimSpace(portStr))
			if err != nil || port < 1 || port > 65535 {
				port = 465
			}
			username, _, _ := s.configStore.Get(ctx, "mailUsername")
			password, _, _ := s.configStore.Get(ctx, "mailPassword")
			fromName, _, _ := s.configStore.Get(ctx, "mailFromName")
			secureStr, _, _ := s.configStore.Get(ctx, "mailSecure")
			secure := true
			if parsed, err := strconv.ParseBool(strings.TrimSpace(secureStr)); err == nil {
				secure = parsed
			}
			return SMTPMailSender{
				Host:        host,
				Port:        port,
				Username:    username,
				Password:    password,
				FromName:    fromName,
				FromAddress: fromAddr,
				Secure:      secure,
				Timeout:     12 * time.Second,
			}, nil
		}
	}
	if s.Config.MailSender != nil {
		return s.Config.MailSender, nil
	}
	return nil, errors.New("请先在 SMTP 发件配置中填写并保存主机与发件地址")
}

func (s *Server) handleAdminMailTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.adminSessions.Get(r.Header.Get("X-Admin-Session")); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
		return
	}
	var input struct {
		To       string             `json:"to"`
		Scene    string             `json:"scene"`
		Template *mailTemplateEntry `json:"template"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	to := strings.TrimSpace(input.To)
	if parsed, err := mail.ParseAddress(to); err != nil || parsed.Address != to {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请输入有效的测试收件邮箱地址"})
		return
	}
	if !isValidMailScene(input.Scene) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "邮件场景无效"})
		return
	}
	var entry mailTemplateEntry
	customized := false
	if input.Template != nil {
		validated, err := validateMailTemplateEntry(input.Scene, *input.Template)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		entry = mergeMailTemplateEntry(input.Scene, validated)
		customized = true
	} else {
		entry, customized = s.loadMailTemplateEntry(r.Context(), input.Scene)
	}
	sender, err := s.resolveLiveMailSender(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	rendered := renderMailTemplateEntry(input.Scene, entry, customized, sampleVarsForMailScene(input.Scene))
	rendered.To = to
	sendCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if rich, ok := sender.(RichMailSender); ok {
		err = rich.SendMessage(sendCtx, rendered)
	} else {
		err = sender.Send(sendCtx, rendered.To, rendered.Subject, rendered.TextBody)
	}
	if err != nil {
		log.Printf("mail test send failed (to=%s): %v", to, err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "测试邮件发送失败，请检查 SMTP 配置与服务端日志"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "测试邮件已发送至 " + to})
}
