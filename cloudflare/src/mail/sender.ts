export type MailScene = "register" | "reset" | "test";

export interface MailConfig {
  provider: "disabled" | "resend" | "webhook";
  enabled: boolean;
  fromName: string;
  fromAddress: string;
  apiKey: string;
  webhookUrl: string;
  webhookSecret: string;
  templatesJson: string;
}

export interface RenderedMail {
  subject: string;
  html: string;
  text: string;
}

export interface SendMailResult {
  ok: boolean;
  provider: string;
  messageId?: string;
  error?: string;
}

function escapeHtml(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function interpolate(template: string, vars: Record<string, string>, htmlEscape: boolean): string {
  return template.replace(/\{\{\s*([A-Za-z0-9_]+)\s*\}\}/g, (_match, key: string) => {
    const val = vars[key] ?? "";
    return htmlEscape ? escapeHtml(val) : val;
  });
}

const DEFAULT_TEMPLATES: Record<MailScene, { subject: string; text: string; html: string }> = {
  register: {
    subject: "【{{siteName}}】账号注册验证码",
    text: "你好 {{username}}，你的注册验证码是：{{code}}，有效期 {{ttlMinutes}} 分钟。如非本人操作请忽略此邮件。",
    html: `<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e5e7eb;border-radius:12px;">
  <h2 style="margin:0 0 12px;color:#111827;">{{siteName}} 账号注册验证</h2>
  <p style="color:#374151;line-height:1.6;">你好 <strong>{{username}}</strong>，欢迎加入服务器！你的注册验证码为：</p>
  <div style="font-size:28px;font-weight:700;letter-spacing:6px;padding:14px 20px;margin:16px 0;background:#f3f4f6;border-radius:8px;text-align:center;color:#111827;">{{code}}</div>
  <p style="color:#6b7280;font-size:13px;">验证码有效期 {{ttlMinutes}} 分钟。如非本人操作，请忽略此邮件。</p>
</div>`,
  },
  reset: {
    subject: "【{{siteName}}】密码重置验证码",
    text: "你好 {{username}}，你的密码重置验证码是：{{code}}，有效期 {{ttlMinutes}} 分钟。如非本人操作请立即检查账号安全。",
    html: `<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e5e7eb;border-radius:12px;">
  <h2 style="margin:0 0 12px;color:#111827;">{{siteName}} 密码重置验证</h2>
  <p style="color:#374151;line-height:1.6;">你好 <strong>{{username}}</strong>，我们收到了你的密码重置请求，验证码为：</p>
  <div style="font-size:28px;font-weight:700;letter-spacing:6px;padding:14px 20px;margin:16px 0;background:#fef2f2;border-radius:8px;text-align:center;color:#b91c1c;">{{code}}</div>
  <p style="color:#6b7280;font-size:13px;">验证码有效期 {{ttlMinutes}} 分钟。如非本人操作，请忽略此邮件。</p>
</div>`,
  },
  test: {
    subject: "【{{siteName}}】邮件通道测试成功",
    text: "这是一封来自 {{siteName}}（Cloudflare Workers 版）的测试邮件，当前邮件通道工作正常。",
    html: `<div style="font-family:sans-serif;max-width:520px;margin:0 auto;padding:24px;border:1px solid #e5e7eb;border-radius:12px;">
  <h2 style="margin:0 0 12px;color:#059669;">{{siteName}} 邮件通道测试</h2>
  <p style="color:#374151;line-height:1.6;">如果你收到这封邮件，说明你的 Cloudflare Workers HTTP 邮件通道已配置成功。</p>
</div>`,
  },
};

export function renderMailTemplate(
  scene: MailScene,
  vars: { username?: string; code?: string; ttlMinutes?: number; siteName?: string },
  customTemplatesJson?: string,
): RenderedMail {
  const base = DEFAULT_TEMPLATES[scene] || DEFAULT_TEMPLATES.test;
  let subjectTpl = base.subject;
  let htmlTpl = base.html;
  let textTpl = base.text;

  if (customTemplatesJson && customTemplatesJson.trim()) {
    try {
      const parsed = JSON.parse(customTemplatesJson) as Record<
        string,
        { subject?: string; html?: string; text?: string }
      >;
      const override = parsed?.[scene];
      if (override) {
        if (typeof override.subject === "string" && override.subject.trim()) subjectTpl = override.subject;
        if (typeof override.html === "string" && override.html.trim()) htmlTpl = override.html;
        if (typeof override.text === "string" && override.text.trim()) textTpl = override.text;
      }
    } catch {
      // 忽略损坏的自定义模板，回退默认模板
    }
  }

  const stringVars: Record<string, string> = {
    username: vars.username || "Player",
    code: vars.code || "123456",
    ttlMinutes: String(vars.ttlMinutes ?? 10),
    siteName: vars.siteName || "Gbcserver-Go",
  };

  return {
    subject: interpolate(subjectTpl, stringVars, false),
    html: interpolate(htmlTpl, stringVars, true),
    text: interpolate(textTpl, stringVars, false),
  };
}

/**
 * 仅在最外层无状态 Worker 中执行外部 HTTP 发信，严禁在 Durable Object 内调用。
 */
export async function sendMail(
  config: MailConfig,
  params: {
    to: string;
    scene: MailScene;
    username?: string;
    code?: string;
    ttlMinutes?: number;
  },
  fetchImpl: typeof fetch = fetch,
): Promise<SendMailResult> {
  if (!config.enabled || config.provider === "disabled") {
    return {
      ok: false,
      provider: "disabled",
      error: "邮件服务未启用，请在管理后台配置 Resend 或 HTTP Webhook 邮件通道",
    };
  }

  const fromName = config.fromName.trim() || "Gbcserver-Go";
  const fromAddress = config.fromAddress.trim();
  const rendered = renderMailTemplate(
    params.scene,
    {
      username: params.username,
      code: params.code,
      ttlMinutes: params.ttlMinutes,
      siteName: fromName,
    },
    config.templatesJson,
  );

  if (config.provider === "resend") {
    if (!config.apiKey.trim()) {
      return { ok: false, provider: "resend", error: "未配置 Resend API Key" };
    }
    if (!fromAddress) {
      return { ok: false, provider: "resend", error: "未配置发件人邮箱地址（mailFromAddress）" };
    }
    const fromHeader = fromName ? `${fromName} <${fromAddress}>` : fromAddress;
    try {
      const resp = await fetchImpl("https://api.resend.com/emails", {
        method: "POST",
        headers: {
          Authorization: `Bearer ${config.apiKey.trim()}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          from: fromHeader,
          to: [params.to.trim()],
          subject: rendered.subject,
          html: rendered.html,
          text: rendered.text,
        }),
      });
      if (!resp.ok) {
        const errText = await resp.text().catch(() => "");
        return {
          ok: false,
          provider: "resend",
          error: `Resend 发信失败 (HTTP ${resp.status}): ${errText.slice(0, 200)}`,
        };
      }
      const data = (await resp.json().catch(() => ({}))) as { id?: string };
      return { ok: true, provider: "resend", messageId: data.id };
    } catch (err) {
      return {
        ok: false,
        provider: "resend",
        error: `Resend 请求异常: ${err instanceof Error ? err.message : String(err)}`,
      };
    }
  }

  if (config.provider === "webhook") {
    const url = config.webhookUrl.trim();
    if (!/^https?:\/\//i.test(url)) {
      return { ok: false, provider: "webhook", error: "Webhook 发信地址必须是有效的 HTTP/HTTPS URL" };
    }
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
    };
    if (config.webhookSecret.trim()) {
      headers.Authorization = `Bearer ${config.webhookSecret.trim()}`;
      headers["X-Webhook-Secret"] = config.webhookSecret.trim();
    }
    try {
      const resp = await fetchImpl(url, {
        method: "POST",
        headers,
        body: JSON.stringify({
          scene: params.scene,
          to: params.to.trim(),
          from: fromAddress,
          fromName,
          subject: rendered.subject,
          html: rendered.html,
          text: rendered.text,
          username: params.username || "",
          code: params.code || "",
          timestamp: new Date().toISOString(),
        }),
      });
      if (!resp.ok) {
        const errText = await resp.text().catch(() => "");
        return {
          ok: false,
          provider: "webhook",
          error: `Webhook 发信失败 (HTTP ${resp.status}): ${errText.slice(0, 200)}`,
        };
      }
      return { ok: true, provider: "webhook" };
    } catch (err) {
      return {
        ok: false,
        provider: "webhook",
        error: `Webhook 请求异常: ${err instanceof Error ? err.message : String(err)}`,
      };
    }
  }

  return { ok: false, provider: config.provider, error: "不支持的邮件通道类型" };
}
