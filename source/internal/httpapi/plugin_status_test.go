package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gbcserver/source/internal/plugin"
)

func TestDispatchPluginAlertSendsEmailAndWebhookAndRespectsRecoveryToggle(t *testing.T) {
	server, _ := testServer(t)
	mail := &recordedStatusMail{}
	server.Config.MailEnabled = true
	server.Config.MailEnabledExplicit = true
	server.Config.StatusAlertEmailEnabled = true
	server.Config.StatusAlertEmail = "ops@example.test"
	server.Config.StatusAlertWebhookEnabled = true
	server.Config.StatusAlertRecoveryEnabled = true
	server.Config.MailSender = mail

	var webhookMu sync.Mutex
	var webhookPayloads []map[string]any
	webhook := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("Webhook JSON 无效: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		webhookMu.Lock()
		webhookPayloads = append(webhookPayloads, payload)
		webhookMu.Unlock()
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	if err := server.configStore.Set(context.Background(), "allowPrivateAlertWebhook", "true"); err != nil {
		t.Fatal(err)
	}
	server.Config.StatusAlertWebhookURL = webhook.URL

	failedSince := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	outageAt := time.Now().Truncate(time.Second)

	server.DispatchPluginAlert(context.Background(), plugin.AlertEvent{
		Event: "outage",
		Endpoint: plugin.EndpointStatus{
			Key:         "whitelist",
			Name:        "白名单插件",
			Address:     "127.0.0.1:18094",
			Ready:       false,
			LastError:   "bind: address already in use",
			FailedSince: failedSince.UnixMilli(),
			AlertSent:   true,
		},
		FailedSince: failedSince,
		OccurredAt:  outageAt,
	})

	server.DispatchPluginAlert(context.Background(), plugin.AlertEvent{
		Event: "recovery",
		Endpoint: plugin.EndpointStatus{
			Key:     "whitelist",
			Name:    "白名单插件",
			Address: "127.0.0.1:18094",
			Ready:   true,
		},
		FailedSince: failedSince,
		OccurredAt:  outageAt.Add(30 * time.Second),
	})

	// 关闭恢复通知后，再次触发 recovery 不应发送邮件或 Webhook
	server.Config.StatusAlertRecoveryEnabled = false
	server.DispatchPluginAlert(context.Background(), plugin.AlertEvent{
		Event: "recovery",
		Endpoint: plugin.EndpointStatus{
			Key:     "coupon",
			Name:    "兑换插件",
			Address: "127.0.0.1:18095",
			Ready:   true,
		},
		FailedSince: failedSince,
		OccurredAt:  outageAt.Add(time.Minute),
	})

	if len(mail.Subjects) != 2 {
		t.Fatalf("期望发送 2 封插件告警/恢复邮件，实际=%d (%v)", len(mail.Subjects), mail.Subjects)
	}
	if !strings.Contains(mail.Subjects[0], "告警") || !strings.Contains(mail.Subjects[1], "恢复") {
		t.Fatalf("邮件主题不符合预期: %v", mail.Subjects)
	}
	webhookMu.Lock()
	defer webhookMu.Unlock()
	if len(webhookPayloads) != 2 {
		t.Fatalf("期望发送 2 次插件 Webhook，实际=%d", len(webhookPayloads))
	}
	if webhookPayloads[0]["event"] != "plugin_outage" || webhookPayloads[1]["event"] != "plugin_recovery" {
		t.Fatalf("Webhook event 不符合预期: %+v", webhookPayloads)
	}
}

func TestPluginStatusesDefensiveCopy(t *testing.T) {
	server, _ := testServer(t)
	source := []plugin.EndpointStatus{
		{Key: "whitelist", Name: "白名单插件", Address: "127.0.0.1:18094", Ready: true},
		{Key: "coupon", Name: "兑换插件", Address: "127.0.0.1:18095", Ready: false, LastError: "port busy", AlertSent: true},
	}
	server.Config.PluginStatusProvider = func() []plugin.EndpointStatus { return source }

	got := server.pluginStatuses()
	if len(got) != 2 || !got[0].Ready || got[1].Ready || !got[1].AlertSent {
		t.Fatalf("pluginStatuses 返回不符合预期: %+v", got)
	}
	got[0].Ready = false
	if !source[0].Ready {
		t.Fatal("pluginStatuses 应返回副本而不修改原切片")
	}
}

func TestDispatchPluginAlertDistinguishesHandshakeFromBindOutage(t *testing.T) {
	server, _ := testServer(t)
	mail := &recordedStatusMail{}
	server.Config.MailEnabled = true
	server.Config.MailEnabledExplicit = true
	server.Config.StatusAlertEmailEnabled = true
	server.Config.StatusAlertEmail = "ops@example.test"
	server.Config.StatusAlertWebhookEnabled = true
	server.Config.StatusAlertRecoveryEnabled = true
	server.Config.MailSender = mail

	var webhookMu sync.Mutex
	var webhookPayloads []map[string]any
	webhook := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("Webhook JSON 无效: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		webhookMu.Lock()
		webhookPayloads = append(webhookPayloads, payload)
		webhookMu.Unlock()
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	if err := server.configStore.Set(context.Background(), "allowPrivateAlertWebhook", "true"); err != nil {
		t.Fatal(err)
	}
	server.Config.StatusAlertWebhookURL = webhook.URL

	failedSince := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	now := time.Now().Truncate(time.Second)

	// 端口已监听但等待 MC 握手超时
	server.DispatchPluginAlert(context.Background(), plugin.AlertEvent{
		Event: "outage",
		Endpoint: plugin.EndpointStatus{
			Key:         "whitelist",
			Name:        "GBCPlugin 插件接口",
			Address:     "127.0.0.1:18094",
			Listening:   true,
			Ready:       false,
			LastError:   "等待 MC 插件握手",
			FailedSince: failedSince.UnixMilli(),
			AlertSent:   true,
		},
		FailedSince: failedSince,
		OccurredAt:  now,
	})

	// MC 握手恢复
	server.DispatchPluginAlert(context.Background(), plugin.AlertEvent{
		Event: "recovery",
		Endpoint: plugin.EndpointStatus{
			Key:       "whitelist",
			Name:      "GBCPlugin 插件接口",
			Address:   "127.0.0.1:18094",
			Listening: true,
			Ready:     true,
		},
		FailedSince: failedSince,
		OccurredAt:  now.Add(15 * time.Second),
	})

	if len(mail.Subjects) != 2 {
		t.Fatalf("期望 2 封邮件，实际=%d", len(mail.Subjects))
	}
	if !strings.Contains(mail.Subjects[0], "握手告警") {
		t.Fatalf("listening=true 时告警主题应包含“握手告警”，实际=%q", mail.Subjects[0])
	}
	if !strings.Contains(mail.Subjects[1], "握手恢复") {
		t.Fatalf("listening=true 时恢复主题应包含“握手恢复”，实际=%q", mail.Subjects[1])
	}
	webhookMu.Lock()
	defer webhookMu.Unlock()
	if len(webhookPayloads) != 2 {
		t.Fatalf("期望 2 次 Webhook，实际=%d", len(webhookPayloads))
	}
	ep, _ := webhookPayloads[0]["endpoint"].(map[string]any)
	if listening, _ := ep["listening"].(bool); !listening {
		t.Fatalf("Webhook endpoint 应透传 listening=true: %+v", webhookPayloads[0])
	}
	if state, _ := webhookPayloads[0]["state"].(string); !strings.Contains(state, "握手") {
		t.Fatalf("Webhook 告警 state 应区分握手异常，实际=%q", state)
	}
	if state, _ := webhookPayloads[1]["state"].(string); !strings.Contains(state, "握手") {
		t.Fatalf("Webhook 恢复 state 应区分握手恢复，实际=%q", state)
	}
}
