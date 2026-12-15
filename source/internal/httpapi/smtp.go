package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// SMTPMailSender 是可替换的生产邮件发送器。密码只从运行时配置读取，不写入日志。
type SMTPMailSender struct {
	Host        string
	Port        int
	Username    string
	Password    string
	FromName    string
	FromAddress string
	Secure      bool
	Timeout     time.Duration
}

// Send 发送纯文本邮件；Secure=true 时使用 SMTPS，其他情况优先使用 STARTTLS。
func (s SMTPMailSender) Send(ctx context.Context, to, subject, body string) error {
	return s.SendMessage(ctx, MailMessage{To: to, Subject: subject, TextBody: body})
}

// SendMessage 发送纯文本或 HTML + 纯文本（multipart/alternative）邮件。
// SendMessage sends plain-text email or multipart/alternative HTML and plain-text email.
func (s SMTPMailSender) SendMessage(ctx context.Context, msg MailMessage) error {
	if strings.TrimSpace(s.Host) == "" || s.Port < 1 || s.Port > 65535 {
		return errors.New("SMTP 配置不完整")
	}
	to := strings.TrimSpace(msg.To)
	from := strings.TrimSpace(s.FromAddress)
	if from == "" || to == "" {
		return errors.New("邮件地址不能为空")
	}
	if strings.ContainsAny(from, "\r\n") || strings.ContainsAny(to, "\r\n") {
		return errors.New("邮件地址包含非法换行字符")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.DeadlineExceeded
		}
		if remaining < timeout {
			timeout = remaining
		}
	}
	address := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if s.Secure {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12},
		}
		conn, err = tlsDialer.DialContext(ctx, "tcp", address)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	client, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return fmt.Errorf("创建 SMTP 客户端失败: %w", err)
	}
	defer client.Close()
	if hasStartTLS, _ := client.Extension("STARTTLS"); !s.Secure && hasStartTLS {
		if err := client.StartTLS(&tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("SMTP STARTTLS 失败: %w", err)
		}
	}
	if s.Username != "" {
		auth := smtp.PlainAuth("", s.Username, s.Password, s.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP 发件人被拒绝: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP 收件人被拒绝: %w", err)
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP 开始写信失败: %w", err)
	}
	var message string
	if strings.TrimSpace(msg.HTMLBody) != "" {
		message = buildMultipartMail(s.FromName, from, to, msg.Subject, msg.TextBody, msg.HTMLBody)
	} else {
		message = buildPlainMail(s.FromName, from, to, msg.Subject, msg.TextBody)
	}
	if _, err := io.WriteString(writer, message); err != nil {
		_ = writer.Close()
		return fmt.Errorf("SMTP 写信失败: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("SMTP 提交邮件失败: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP 结束会话失败: %w", err)
	}
	return nil
}

func sanitizeMailHeaderText(value string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(value))
}

func formatFromHeader(fromName, from string) string {
	cleanName := sanitizeMailHeaderText(fromName)
	cleanFrom := sanitizeMailHeaderText(from)
	if cleanName != "" {
		return fmt.Sprintf("=?UTF-8?B?%s?= <%s>", encodeHeader(cleanName), cleanFrom)
	}
	return cleanFrom
}

func buildPlainMail(fromName, from, to, subject, body string) string {
	return "From: " + formatFromHeader(fromName, from) + "\r\n" +
		"To: " + sanitizeMailHeaderText(to) + "\r\n" +
		"Subject: =?UTF-8?B?" + encodeHeader(sanitizeMailHeaderText(subject)) + "?=\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n\r\n" + body + "\r\n"
}

func buildMultipartMail(fromName, from, to, subject, textBody, htmlBody string) string {
	if strings.TrimSpace(textBody) == "" {
		textBody = stripHTMLTags(htmlBody)
	}
	var randomBytes [12]byte
	_, _ = rand.Read(randomBytes[:])
	boundary := "gbc-mail-" + hex.EncodeToString(randomBytes[:])
	var builder strings.Builder
	builder.WriteString("From: " + formatFromHeader(fromName, from) + "\r\n")
	builder.WriteString("To: " + sanitizeMailHeaderText(to) + "\r\n")
	builder.WriteString("Subject: =?UTF-8?B?" + encodeHeader(sanitizeMailHeaderText(subject)) + "?=\r\n")
	builder.WriteString("MIME-Version: 1.0\r\n")
	builder.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n")
	builder.WriteString("--" + boundary + "\r\n")
	builder.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	builder.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	builder.WriteString(wrapBase64([]byte(textBody)))
	builder.WriteString("\r\n--" + boundary + "\r\n")
	builder.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	builder.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	builder.WriteString(wrapBase64([]byte(htmlBody)))
	builder.WriteString("\r\n--" + boundary + "--\r\n")
	return builder.String()
}

func wrapBase64(data []byte) string {
	encoded := base64.StdEncoding.EncodeToString(data)
	if len(encoded) <= 76 {
		return encoded
	}
	var builder strings.Builder
	builder.Grow(len(encoded) + len(encoded)/38)
	for index := 0; index < len(encoded); index += 76 {
		end := index + 76
		if end > len(encoded) {
			end = len(encoded)
		}
		if index > 0 {
			builder.WriteString("\r\n")
		}
		builder.WriteString(encoded[index:end])
	}
	return builder.String()
}

func encodeHeader(value string) string {
	return base64.StdEncoding.EncodeToString([]byte(value))
}
