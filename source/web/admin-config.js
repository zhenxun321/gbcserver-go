(() => {
  const sessionKey = 'adminSession';
  const clearableConfigKeys = new Set([
    'mailHost', 'mailUsername', 'mailFromName', 'mailFromAddress', 'mailTemplates',
    'statusAlertEmail', 'statusAlertWebhookOutageBody', 'statusAlertWebhookRecoveryBody',
    'statusServers', 'statusAPIs',
    'trustedProxies', 'pluginAllowedCIDRs', 'ipBlacklist', 'ipWhitelist', 'httpListenHost', 'httpsRedirectHost', 'updateCheckAPIBase', 'dbBackupDir',
    'announcements'
  ]);
  const readOnlyPathConfigKeys = new Set(['staticDir', 'avatarDir', 'tlsCertFile', 'tlsKeyFile']);
  let loadedAdminUsername = '';
  const form = document.querySelector('#configForm');
  const message = document.querySelector('#message');
  const status = document.querySelector('#admin-config-status');
  const defaultStatusAPIs = [
    { name: 'api.mcsrvstat.us', url: 'https://api.mcsrvstat.us/3/{hostport}' },
    { name: 'mcapi.us', url: 'https://mcapi.us/server/status?ip={host}&port={port}' },
    { name: 'api.minetools.eu', url: 'https://api.minetools.eu/ping/{host}/{port}' }
  ];

  function setMessage(text) {
    if (message) message.textContent = text || '';
  }

  function currentSession() {
    return localStorage.getItem(sessionKey) || '';
  }

  async function responseJSON(response, fallback) {
    const data = await response.json().catch(() => ({}));
    if (!response.ok || data.success === false) throw new Error(data.message || fallback);
    return data;
  }

  async function requestConfig(method, values, extra = {}) {
    const payload = method === 'PUT' || values
      ? { action: 'update', values: values || {}, ...extra }
      : { action: 'get' };
    const options = {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify(payload)
    };
    return responseJSON(await fetch('/api/admin/config', options), '管理员会话已失效');
  }

  async function requestUpdate(action = 'status') {
    const response = await fetch('/api/admin/update', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify({ action })
    });
    return responseJSON(response, '更新检测失败');
  }

  function sanitizeExternalHTTPSURL(raw) {
    const trimmed = String(raw || '').trim();
    if (!trimmed) return '';
    try {
      const parsed = new URL(trimmed);
      if (parsed.protocol === 'https:') {
        return parsed.href;
      }
    } catch {
      return '';
    }
    return '';
  }

  let latestUpdateInfo = null;
  let updateResumePollTimer = null;

  function formatUpdateBytes(bytes) {
    const n = Number(bytes || 0);
    if (!Number.isFinite(n) || n <= 0) return '0 B';
    if (n < 1024) return `${Math.round(n)} B`;
    const units = ['KB', 'MB', 'GB'];
    let value = n / 1024;
    for (let i = 0; i < units.length; i += 1) {
      if (value < 1024 || i === units.length - 1) {
        return `${value.toFixed(1)} ${units[i]}`;
      }
      value /= 1024;
    }
    return `${n} B`;
  }

  function formatUpdateStageLabel(stage) {
    const map = {
      checksum: '正在获取校验文件',
      downloading: '正在下载更新包',
      verifying: '正在校验 SHA-256',
      extracting: '正在解压主程序',
      replacing: '正在替换主程序',
      restarting: '正在重启服务',
      failed: '更新失败'
    };
    return map[String(stage || '').toLowerCase()] || '处理中';
  }

  function renderUpdateProgress(update) {
    const wrap = document.querySelector('#updateProgressWrap');
    const track = document.querySelector('#updateProgressTrack');
    const bar = document.querySelector('#updateProgressBar');
    const stageEl = document.querySelector('#updateProgressStage');
    const detailEl = document.querySelector('#updateProgressDetail');
    if (!wrap || !track || !bar || !stageEl || !detailEl) return;
    const stage = String(update?.updateStage || '').toLowerCase();
    const active = Boolean(update?.updating || stage === 'restarting');
    wrap.hidden = !active;
    if (!active) return;

    stageEl.textContent = formatUpdateStageLabel(stage);
    const downloaded = Number(update?.downloadedBytes || 0);
    const total = Number(update?.totalBytes || 0);
    const speed = Number(update?.bytesPerSecond || 0);
    const rawPercent = typeof update?.progressPercent === 'number' ? update.progressPercent : -1;
    const indeterminate = stage === 'checksum' || (stage === 'downloading' && (total <= 0 || rawPercent < 0));

    track.classList.toggle('is-indeterminate', indeterminate);
    if (indeterminate) {
      bar.style.width = '';
      track.removeAttribute('aria-valuenow');
      const parts = [];
      if (downloaded > 0) parts.push(formatUpdateBytes(downloaded));
      if (speed > 0) parts.push(`${formatUpdateBytes(speed)}/s`);
      detailEl.textContent = parts.join(' · ') || '...';
      return;
    }
    const pct = Math.max(0, Math.min(100, Math.round(rawPercent)));
    bar.style.width = `${pct}%`;
    track.setAttribute('aria-valuenow', String(pct));
    const parts = [];
    if (total > 0) {
      parts.push(`${formatUpdateBytes(downloaded)} / ${formatUpdateBytes(total)}`);
    }
    parts.push(`${pct}%`);
    if (stage === 'downloading' && speed > 0) {
      parts.push(`${formatUpdateBytes(speed)}/s`);
    }
    detailEl.textContent = parts.join(' · ');
  }

  function renderPluginUpdateStatus(update) {
    const statusEl = document.querySelector('#pluginVersionStatus');
    const linkEl = document.querySelector('#pluginDownloadLink');
    if (!statusEl || !update) return;
    const connected = Array.isArray(update.connectedPlugins) ? update.connectedPlugins : [];
    const target = String(update.latestPluginVersion || update.bundledPluginVersion || '').trim();
    const safeURL = sanitizeExternalHTTPSURL(update.pluginAssetUrl || update.releaseUrl);
    if (linkEl) {
      if (update.hasPluginUpdate && safeURL) {
        linkEl.href = safeURL;
        linkEl.hidden = false;
      } else {
        linkEl.removeAttribute('href');
        linkEl.hidden = true;
      }
    }
    const connectedText = connected.map((item) => {
      const label = item.serverName || item.serverId || 'MC';
      const ver = item.pluginVersion ? `v${item.pluginVersion}` : '未知版本';
      return `${label} ${ver}`;
    }).join(' / ');
    if (!connected.length) {
      statusEl.style.color = '';
      statusEl.textContent = target
        ? `暂未检测到在线 MC 插件（推荐插件版本：v${target}）`
        : '暂未检测到在线 MC 插件';
      return;
    }
    if (update.hasPluginUpdate && target) {
      statusEl.style.color = 'var(--warning, #f59e0b)';
      statusEl.textContent = `发现 MC 插件新版本：v${target}（当前在线：${connectedText} · 建议下载升级）`;
      return;
    }
    statusEl.style.color = '';
    statusEl.textContent = target
      ? `当前在线 MC 插件：${connectedText}（已是最新 v${target}）`
      : `当前在线 MC 插件：${connectedText}`;
  }

  function renderUpdateStatus(update) {
    latestUpdateInfo = update || null;
    const statusEl = document.querySelector('#updateCheckStatus');
    const linkEl = document.querySelector('#updateReleaseLink');
    const applyBtn = document.querySelector('#applyUpdateNowButton');
    if (!statusEl || !update) return;
    renderUpdateProgress(update);
    renderPluginUpdateStatus(update);
    const current = update.currentVersion ? `v${update.currentVersion}` : '当前版本';
    if (linkEl) {
      const safeURL = sanitizeExternalHTTPSURL(update.releaseUrl);
      if (safeURL) {
        linkEl.href = safeURL;
        linkEl.hidden = false;
      } else {
        linkEl.removeAttribute('href');
        linkEl.hidden = true;
      }
    }
    if (applyBtn) {
      applyBtn.hidden = !(update.hasUpdate && update.canSelfUpdate);
      applyBtn.disabled = Boolean(update.updating);
    }
    if (update.updating || update.updateMessage) {
      statusEl.textContent = update.updateMessage || (update.latestTag ? `正在更新到 ${update.latestTag}...` : '正在更新到最新版本...');
      return;
    }
    if (update.error) {
      statusEl.textContent = `当前版本：${current}（检测失败：${update.error}）`;
      return;
    }
    if (update.hasUpdate && update.latestTag) {
      statusEl.textContent = update.canSelfUpdate && update.assetName
        ? `发现新版本：${update.latestTag}（当前 ${current} · 可一键更新 ${update.assetName}）`
        : `发现新版本：${update.latestTag}（当前 ${current} · 请前往 Release 手动下载）`;
      return;
    }
    if (update.checkedAt) {
      statusEl.textContent = update.latestTag
        ? `当前版本：${current}（已是最新，最新 ${update.latestTag}）`
        : `当前版本：${current}（已是最新）`;
      return;
    }
    statusEl.textContent = update.enabled === false
      ? `当前版本：${current}（已停用自动检测）`
      : `当前版本：${current}（等待检测）`;
  }

  async function requestServiceControl(action) {
    const response = await fetch('/api/admin/control', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify({ action })
    });
    return responseJSON(response, '服务操作失败');
  }

  function syncServiceControlButtons(control) {
    if (!control || typeof control !== 'object') return;
    const available = Boolean(control.available);
    const autostartSupported = Boolean(control.autostartSupported);
    const autostartInstalled = Boolean(control.autostartInstalled);
    const systemdManaged = Boolean(control.systemdManaged);
    const reloadBtn = document.querySelector('#reloadServiceButton');
    const stopBtn = document.querySelector('#stopServiceButton');
    const installBtn = document.querySelector('#installAutostartButton');
    const uninstallBtn = document.querySelector('#uninstallAutostartButton');
    if (reloadBtn) reloadBtn.hidden = !available;
    if (stopBtn) stopBtn.hidden = !available;
    if (installBtn) {
      installBtn.hidden = !available || !autostartSupported || autostartInstalled || systemdManaged;
    }
    if (uninstallBtn) {
      uninstallBtn.hidden = !available || !autostartSupported || !autostartInstalled;
    }
  }

  function translate(text) {
    return window.GBCI18N?.t(text) || text;
  }

  function setTOTPEnrollmentVisible(visible, restoreFocus = false) {
    const enrollment = document.querySelector('#admin-totp-enrollment');
    const begin = document.querySelector('#admin-totp-begin');
    if (enrollment) {
      enrollment.hidden = !visible;
      enrollment.setAttribute('aria-hidden', String(!visible));
    }
    if (begin) {
      begin.setAttribute('aria-expanded', String(visible));
      begin.textContent = translate(visible
        ? '取消设置'
        : (begin.dataset.totpEnabled === 'true' ? '更换验证器' : '启用双重验证'));
    }
    if (!visible) {
      clearTOTPEnrollment();
      if (restoreFocus) begin?.focus();
    }
  }

  function clearTOTPEnrollment() {
    document.querySelector('#admin-totp-qr')?.removeAttribute('src');
    const secret = document.querySelector('#admin-totp-secret');
    if (secret) secret.textContent = '';
    const confirmCode = document.querySelector('#admin-totp-confirm-code');
    if (confirmCode) confirmCode.value = '';
    const copyButton = document.querySelector('#admin-totp-copy-secret');
    if (copyButton) copyButton.disabled = true;
  }

  function setTOTPDisableVisible(visible) {
    const disableForm = document.querySelector('#admin-totp-disable-form');
    const disable = document.querySelector('#admin-totp-disable');
    if (disableForm) {
      disableForm.hidden = !visible;
      disableForm.setAttribute('aria-hidden', String(!visible));
    }
    if (disable) disable.setAttribute('aria-expanded', String(visible));
  }

  function setTOTPState(enabled) {
    const state = document.querySelector('#admin-totp-state');
    const begin = document.querySelector('#admin-totp-begin');
    const disable = document.querySelector('#admin-totp-disable');
    const currentField = document.querySelector('#admin-totp-current-field');
    if (state) state.textContent = translate(enabled ? '双重验证已启用' : '双重验证未启用');
    if (begin) begin.dataset.totpEnabled = String(enabled);
    if (disable) disable.hidden = !enabled;
    if (currentField) currentField.hidden = !enabled;
    setTOTPEnrollmentVisible(false);
    setTOTPDisableVisible(false);
    document.querySelector('#admin-totp-confirm')?.replaceChildren(document.createTextNode(translate(enabled ? '验证并更换' : '验证并启用')));
  }

  function setTOTPMessage(text) {
    const message = document.querySelector('#admin-totp-message');
    if (message) message.textContent = text ? translate(text) : '';
  }

  async function requestAdminTOTP(action, values = {}) {
    const response = await fetch(`/api/admin/totp/${action}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify(values)
    });
    return responseJSON(response, '双重验证操作失败');
  }

  async function refreshTOTPState() {
    const result = await responseJSON(await fetch('/api/admin/status', {
      method: 'POST',
      cache: 'no-store',
      headers: { 'X-Admin-Session': currentSession() }
    }), '无法读取双重验证状态');
    setTOTPState(Boolean(result.totpEnabled));
    return Boolean(result.totpEnabled);
  }

  function parsePort(value) {
    const port = Number.parseInt(String(value ?? '').trim(), 10);
    return Number.isInteger(port) && port > 0 && port <= 65535 ? port : '';
  }

  function parseLegacyHostPort(value) {
    const text = String(value || '').trim();
    if (text.startsWith('[')) {
      const closing = text.indexOf(']:');
      if (closing > 0) return { host: text.slice(1, closing), port: parsePort(text.slice(closing + 2)) };
    }
    const match = text.match(/^(.*):([0-9]+)$/);
    if (match) return { host: match[1], port: parsePort(match[2]) };
    return { host: text, port: '' };
  }

  function normalizeRecordType(item) {
    const raw = String(item?.recordType ?? item?.type ?? '').trim().toLowerCase();
    if (raw === 'srv' || item?.useSRV === true) return 'srv';
    return 'a';
  }

  function parseConfigList(key, raw) {
    if (Array.isArray(raw)) return raw;
    const text = String(raw ?? '').trim();
    if (!text) return key === 'statusAPIs' ? defaultStatusAPIs.map(item => ({ ...item })) : [];
    if (text.toLowerCase() === 'none') return [];
    try {
      const parsed = JSON.parse(text);
      const values = Array.isArray(parsed)
        ? parsed
        : (key === 'statusServers' ? parsed?.servers : parsed?.apis);
      if (Array.isArray(values)) return values;
    } catch (_) {
      // 继续按旧版逗号格式解析。
    }
    return text.split(',').map(item => item.trim()).filter(Boolean).map(item => {
      const separator = item.indexOf('=');
      if (separator < 1) return null;
      const name = item.slice(0, separator).trim();
      const value = item.slice(separator + 1).trim();
      if (key === 'statusServers') {
        if (value.toLowerCase().startsWith('srv://')) {
          const endpoint = parseLegacyHostPort(value.slice(6));
          return { name, recordType: 'srv', host: endpoint.host, port: endpoint.port };
        }
        const endpoint = parseLegacyHostPort(value);
        return { name, recordType: 'a', host: endpoint.host, port: endpoint.port };
      }
      return { name, url: value };
    }).filter(Boolean);
  }

  function normalizedListValue(key, item) {
    if (key === 'statusServers') {
      const endpoint = parseLegacyHostPort(item?.host || '');
      const recordType = normalizeRecordType(item);
      return {
        name: String(item?.name ?? '').trim(),
        serverId: String(item?.serverId ?? item?.server_id ?? '').trim(),
        recordType,
        host: endpoint.host,
        port: parsePort(item?.port ?? item?.defaultPort ?? endpoint.port)
      };
    }
    return {
      name: String(item?.name ?? '').trim(),
      url: String(item?.url ?? item?.URL ?? item?.URLTemplate ?? item?.template ?? '').trim()
    };
  }

  function createListInput(label, field, value, type = 'text', placeholder = '') {
    const wrapper = document.createElement('label');
    wrapper.className = 'status-list-control';
    const caption = document.createElement('span');
    caption.textContent = label;
    const input = document.createElement('input');
    input.type = type;
    input.dataset.field = field;
    input.value = value ?? '';
    input.autocomplete = 'off';
    if (placeholder) input.placeholder = placeholder;
    input.setAttribute('aria-label', label);
    wrapper.append(caption, input);
    return wrapper;
  }

  function createRecordTypeSelect(value) {
    const wrapper = document.createElement('label');
    wrapper.className = 'status-list-control';
    const caption = document.createElement('span');
    caption.textContent = '记录类型';
    const select = document.createElement('select');
    select.dataset.field = 'recordType';
    select.setAttribute('aria-label', '记录类型');
    const optA = document.createElement('option');
    optA.value = 'a';
    optA.textContent = 'A / AAAA + 端口';
    const optSRV = document.createElement('option');
    optSRV.value = 'srv';
    optSRV.textContent = 'SRV 记录';
    select.append(optA, optSRV);
    select.value = value === 'srv' ? 'srv' : 'a';
    wrapper.append(caption, select);
    return wrapper;
  }

  function updateServerRowMode(row) {
    const typeSelect = row.querySelector('[data-field="recordType"]');
    const hostInput = row.querySelector('[data-field="host"]');
    const portInput = row.querySelector('[data-field="port"]');
    const portCaption = portInput?.closest('.status-list-control')?.querySelector('span');
    const isSRV = typeSelect?.value === 'srv';
    if (hostInput) hostInput.placeholder = isSRV ? 'mc.example.com' : 'v4.example.com';
    if (portInput) portInput.placeholder = isSRV ? '可选（默认 25565）' : '25565';
    if (portCaption) portCaption.textContent = isSRV ? '回退端口（可选）' : '端口';
  }

  function renderStatusList(key, raw) {
    const container = document.querySelector(`#${key}-list`);
    const hidden = document.querySelector(`#${key}`);
    if (!container || !hidden) return;
    container.textContent = '';
    const values = parseConfigList(key, raw).map(item => normalizedListValue(key, item));
    values.forEach(item => {
      const row = document.createElement('div');
      row.className = 'status-list-row';
      row.classList.add(key === 'statusServers' ? 'status-server-row' : 'status-api-row');
      if (key === 'statusServers') {
        const typeControl = createRecordTypeSelect(item.recordType);
        row.append(
          createListInput('名称', 'name', item.name, 'text', '电信线路'),
          createListInput('所属子服 ID（可选）', 'serverId', item.serverId, 'text', '例如 survival'),
          typeControl,
          createListInput('主机', 'host', item.host, 'text'),
          createListInput('端口', 'port', item.port, 'number')
        );
        updateServerRowMode(row);
        typeControl.querySelector('select')?.addEventListener('change', () => {
          updateServerRowMode(row);
          syncStatusList(key);
        });
      } else {
        row.append(
          createListInput('名称', 'name', item.name),
          createListInput('URL 模板', 'url', item.url)
        );
      }
      const remove = document.createElement('button');
      remove.type = 'button';
      remove.className = 'admin-button danger status-list-remove';
      remove.innerHTML = '<i class="fas fa-trash" aria-hidden="true"></i><span>删除</span>';
      remove.title = '删除此项';
      remove.addEventListener('click', async () => {
        const hasContent = [...row.querySelectorAll('input')].some(el => el.value.trim() !== '');
        if (hasContent && typeof window.confirmAdminAction === 'function') {
          const itemName = row.querySelector('[data-field="name"]')?.value.trim() || '未命名';
          const ok = await window.confirmAdminAction({
            title: key === 'statusServers' ? '确认删除状态目标' : '确认删除状态 API',
            message: `确定要移除“${itemName}”吗？保存配置后将停止使用此条目。`,
            confirmText: '确认移除',
            tone: 'danger'
          });
          if (!ok) return;
        }
        row.remove();
        syncStatusList(key);
      });
      row.append(remove);
      container.append(row);
    });
    syncStatusList(key);
  }

  function syncStatusList(key) {
    const container = document.querySelector(`#${key}-list`);
    const hidden = document.querySelector(`#${key}`);
    if (!container || !hidden) return;
    const values = [...container.querySelectorAll('.status-list-row')].map(row => {
      const item = {};
      row.querySelectorAll('[data-field]').forEach(input => { item[input.dataset.field] = input.value.trim(); });
      if (key === 'statusServers') {
        item.recordType = item.recordType === 'srv' ? 'srv' : 'a';
        if (!item.serverId) delete item.serverId;
        const parsedPort = parsePort(item.port);
        if (item.recordType === 'srv') {
          if (parsedPort) item.port = parsedPort;
          else delete item.port;
        } else {
          item.port = parsedPort;
        }
      }
      return item;
    });
    hidden.value = JSON.stringify(values);
  }

  function addStatusListRow(key) {
    const hidden = document.querySelector(`#${key}`);
    const current = hidden ? parseConfigList(key, hidden.value) : [];
    current.push(key === 'statusServers' ? { name: '', recordType: 'a', host: '', port: '' } : { name: '', url: '' });
    renderStatusList(key, current);
    document.querySelector(`#${key}-list .status-list-row:last-child [data-field="name"]`)?.focus();
  }

  // 邮件模板双模式配置（可视化基础配置 / 自定义 HTML 源码）与实时预览
  const mailSceneDefaults = {
    register: {
      mode: 'visual',
      subject: '邮箱验证',
      brandName: '嘎嘣脆综合管理系统',
      accentColor: '#2f6feb',
      title: '注册邮箱验证',
      intro: '你好 {{username}}，你正在注册新账号。请在 {{expiresMinutes}} 分钟内输入下方验证码完成验证：',
      highlightLabel: '邮箱验证码',
      highlightValue: '{{code}}',
      footer: '如非本人操作，请忽略此邮件。本邮件由系统自动发送，请勿直接回复。',
      html: ''
    },
    reset: {
      mode: 'visual',
      subject: '密码修改验证码',
      brandName: '嘎嘣脆综合管理系统',
      accentColor: '#d97706',
      title: '重置账号密码',
      intro: '你好 {{username}}，我们收到了你的密码修改请求。请在 {{expiresMinutes}} 分钟内输入下方验证码确认修改：',
      highlightLabel: '密码修改验证码',
      highlightValue: '{{code}}',
      footer: '如果这不是你本人的操作，请立即检查账号安全并忽略此邮件。',
      html: ''
    },
    statusOutage: {
      mode: 'visual',
      subject: '线路告警：全部线路离线',
      brandName: '嘎嘣脆状态监控',
      accentColor: '#dc2626',
      title: '全部线路已离线',
      intro: '监控检测到所有已配置线路均处于离线状态，请尽快排查服务器或网络连接。',
      highlightLabel: '离线开始时间',
      highlightValue: '{{outageStartedAt}}',
      footer: '此告警由状态监控系统自动触发，发送时间：{{time}}。',
      html: ''
    },
    statusRecovery: {
      mode: 'visual',
      subject: '线路恢复：服务状态正常',
      brandName: '嘎嘣脆状态监控',
      accentColor: '#16a34a',
      title: '线路状态已恢复',
      intro: '监控检测到服务线路已恢复在线状态，系统运行恢复正常。',
      highlightLabel: '故障开始时间',
      highlightValue: '{{outageStartedAt}}',
      footer: '恢复确认时间：{{recoveredAt}}。此通知由状态监控系统自动发送。',
      html: ''
    }
  };

  const mailSceneVars = {
    register: [
      ['{{username}}', '用户名'],
      ['{{email}}', '收件邮箱'],
      ['{{code}}', '6位验证码'],
      ['{{expiresMinutes}}', '有效分钟数'],
      ['{{time}}', '发送时间'],
      ['{{year}}', '当前年份']
    ],
    reset: [
      ['{{username}}', '用户名'],
      ['{{email}}', '收件邮箱'],
      ['{{code}}', '6位验证码'],
      ['{{expiresMinutes}}', '有效分钟数'],
      ['{{time}}', '发送时间'],
      ['{{year}}', '当前年份']
    ],
    statusOutage: [
      ['{{state}}', '状态摘要'],
      ['{{outageStartedAt}}', '离线开始时间'],
      ['{{targetsText}}', '线路纯文本列表'],
      ['{{targetsHtml}}', '线路 HTML 列表'],
      ['{{time}}', '发送时间'],
      ['{{year}}', '当前年份']
    ],
    statusRecovery: [
      ['{{state}}', '状态摘要'],
      ['{{outageStartedAt}}', '故障开始时间'],
      ['{{recoveredAt}}', '恢复时间'],
      ['{{targetsText}}', '线路纯文本列表'],
      ['{{targetsHtml}}', '线路 HTML 列表'],
      ['{{time}}', '发送时间'],
      ['{{year}}', '当前年份']
    ]
  };

  let mailTemplatesState = {};
  let activeMailScene = 'register';
  let lastMailFocusedInput = null;
  let mailPreviewTimer = null;
  let lastVisualSourceHTML = '';

  function cloneDefaultMailTemplates() {
    const out = {};
    Object.keys(mailSceneDefaults).forEach(scene => {
      out[scene] = { ...mailSceneDefaults[scene] };
    });
    return out;
  }

  function parseMailTemplatesConfig(raw) {
    const state = cloneDefaultMailTemplates();
    if (!raw) return state;
    try {
      const parsed = typeof raw === 'string' ? JSON.parse(raw) : raw;
      if (parsed && typeof parsed === 'object') {
        Object.keys(mailSceneDefaults).forEach(scene => {
          const item = parsed[scene];
          if (item && typeof item === 'object') {
            state[scene] = {
              ...mailSceneDefaults[scene],
              ...item,
              mode: item.mode === 'html' ? 'html' : 'visual'
            };
          }
        });
      }
    } catch (_) {
      // 忽略无效旧值并回退默认模板。
    }
    return state;
  }

  function setMailTemplateStatus(text) {
    const node = document.querySelector('#mail-tpl-status');
    if (node) node.textContent = text || '';
  }

  function syncMailTemplatesHidden() {
    const hidden = document.querySelector('#mailTemplates');
    if (!hidden) return;
    const payload = {};
    Object.keys(mailSceneDefaults).forEach(scene => {
      const current = mailTemplatesState[scene] || mailSceneDefaults[scene];
      const def = mailSceneDefaults[scene];
      const modified = Object.keys(def).some(field => String(current[field] ?? '') !== String(def[field] ?? ''));
      if (modified) payload[scene] = current;
    });
    hidden.value = Object.keys(payload).length ? JSON.stringify(payload) : '';
  }

  function renderMailVarsBar(scene) {
    const list = document.querySelector('#mail-tpl-vars');
    if (!list) return;
    list.textContent = '';
    (mailSceneVars[scene] || []).forEach(([token, label]) => {
      const chip = document.createElement('button');
      chip.type = 'button';
      chip.className = 'mail-var-chip';
      chip.textContent = token;
      chip.title = `${translate(label)}: ${translate('点击插入')} ${token}`;
      chip.addEventListener('click', () => insertMailVariable(token));
      list.appendChild(chip);
    });
  }

  function insertMailVariable(token) {
    const current = mailTemplatesState[activeMailScene] || mailSceneDefaults[activeMailScene];
    let target = lastMailFocusedInput;
    if (!target || target.closest('[hidden]')) {
      target = current.mode === 'html'
        ? document.querySelector('#mail-tpl-html')
        : document.querySelector('#mail-tpl-intro');
    }
    if (!target) return;
    const start = Number.isInteger(target.selectionStart) ? target.selectionStart : target.value.length;
    const end = Number.isInteger(target.selectionEnd) ? target.selectionEnd : target.value.length;
    target.value = target.value.slice(0, start) + token + target.value.slice(end);
    target.focus();
    const cursor = start + token.length;
    if (typeof target.setSelectionRange === 'function') target.setSelectionRange(cursor, cursor);
    target.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function applyMailEditorModeUI(mode) {
    const visual = document.querySelector('#mail-tpl-visual-fields');
    const htmlFields = document.querySelector('#mail-tpl-html-fields');
    const isHTML = mode === 'html';
    if (visual) visual.hidden = isHTML;
    if (htmlFields) htmlFields.hidden = !isHTML;
    document.querySelectorAll('[data-mail-mode]').forEach(btn => {
      const active = btn.dataset.mailMode === mode;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-pressed', String(active));
    });
  }

  function renderMailTemplateEditor() {
    const entry = mailTemplatesState[activeMailScene] || { ...mailSceneDefaults[activeMailScene] };
    mailTemplatesState[activeMailScene] = entry;
    document.querySelectorAll('[data-mail-scene]').forEach(btn => {
      const active = btn.dataset.mailScene === activeMailScene;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-selected', String(active));
    });
    const setVal = (sel, val) => {
      const el = document.querySelector(sel);
      if (el) el.value = val ?? '';
    };
    const color = /^#[0-9a-fA-F]{6}$/.test(entry.accentColor || '') ? entry.accentColor : mailSceneDefaults[activeMailScene].accentColor;
    setVal('#mail-tpl-subject', entry.subject);
    setVal('#mail-tpl-brand', entry.brandName);
    setVal('#mail-tpl-color-picker', color);
    setVal('#mail-tpl-color-hex', color);
    setVal('#mail-tpl-title', entry.title);
    setVal('#mail-tpl-intro', entry.intro);
    setVal('#mail-tpl-highlight-label', entry.highlightLabel);
    setVal('#mail-tpl-highlight-value', entry.highlightValue);
    setVal('#mail-tpl-footer', entry.footer);
    setVal('#mail-tpl-html', entry.html);
    applyMailEditorModeUI(entry.mode === 'html' ? 'html' : 'visual');
    renderMailVarsBar(activeMailScene);
    syncMailTemplatesHidden();
    scheduleMailPreview();
  }

  function readMailEditorIntoState() {
    const current = mailTemplatesState[activeMailScene] || { ...mailSceneDefaults[activeMailScene] };
    const getVal = sel => document.querySelector(sel)?.value ?? '';
    current.subject = getVal('#mail-tpl-subject');
    current.brandName = getVal('#mail-tpl-brand');
    const hexVal = getVal('#mail-tpl-color-hex').trim();
    if (/^#[0-9a-fA-F]{6}$/.test(hexVal)) {
      current.accentColor = hexVal;
      const picker = document.querySelector('#mail-tpl-color-picker');
      if (picker && picker.value.toLowerCase() !== hexVal.toLowerCase()) picker.value = hexVal;
    }
    current.title = getVal('#mail-tpl-title');
    current.intro = getVal('#mail-tpl-intro');
    current.highlightLabel = getVal('#mail-tpl-highlight-label');
    current.highlightValue = getVal('#mail-tpl-highlight-value');
    current.footer = getVal('#mail-tpl-footer');
    current.html = getVal('#mail-tpl-html');
    mailTemplatesState[activeMailScene] = current;
    syncMailTemplatesHidden();
  }

  function scheduleMailPreview(immediate = false) {
    if (mailPreviewTimer) window.clearTimeout(mailPreviewTimer);
    mailPreviewTimer = window.setTimeout(() => {
      refreshMailPreview();
    }, immediate ? 0 : 200);
  }

  async function refreshMailPreview() {
    const frame = document.querySelector('#mail-preview-frame');
    const subjectNode = document.querySelector('#mail-preview-subject');
    if (!frame || !currentSession()) return;
    const entry = mailTemplatesState[activeMailScene] || mailSceneDefaults[activeMailScene];
    try {
      const response = await fetch('/api/admin/mail/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
        body: JSON.stringify({ scene: activeMailScene, template: entry })
      });
      const result = await responseJSON(response, '预览生成失败');
      lastVisualSourceHTML = result.visualHtml || '';
      if (subjectNode) subjectNode.textContent = result.subject || '--';
      frame.srcdoc = result.html || '';
    } catch (error) {
      if (subjectNode) subjectNode.textContent = error.message || '预览失败';
    }
  }

  const webhookTemplateVars = [
    ['{{event}}', '事件类型'],
    ['{{status}}', '英文状态'],
    ['{{serverId}}', '子服节点 ID'],
    ['{{state}}', '状态摘要'],
    ['{{time}}', '发送时间'],
    ['{{outageStartedAt}}', '离线开始时间'],
    ['{{recoveredAt}}', '恢复时间'],
    ['{{targets}}', '线路列表文本'],
    ['{{targetsJson}}', '线路 JSON 数组']
  ];
  let lastWebhookFocusedInput = null;

  function setWebhookTestStatus(text) {
    const node = document.querySelector('#webhook-test-status');
    if (node) node.textContent = text ? translate(text) : '';
  }

  const webhookPresetTemplates = {
    generic: {
      outage: JSON.stringify({
        event: '{{event}}',
        status: '{{status}}',
        state: '{{state}}',
        serverId: '{{serverId}}',
        time: '{{time}}',
        outageStartedAt: '{{outageStartedAt}}',
        targets: '{{targets}}',
        targetList: '__TARGETS_JSON__'
      }, null, 2).replace('"__TARGETS_JSON__"', '{{targetsJson}}'),
      recovery: JSON.stringify({
        event: '{{event}}',
        status: '{{status}}',
        state: '{{state}}',
        serverId: '{{serverId}}',
        time: '{{time}}',
        outageStartedAt: '{{outageStartedAt}}',
        recoveredAt: '{{recoveredAt}}',
        targets: '{{targets}}',
        targetList: '__TARGETS_JSON__'
      }, null, 2).replace('"__TARGETS_JSON__"', '{{targetsJson}}')
    },
    dingtalk: {
      outage: JSON.stringify({
        msgtype: 'markdown',
        markdown: {
          title: 'GBC 告警：{{state}}',
          text: '### GBC 服务器告警\n- 状态：{{state}}\n- 子服：{{serverId}}\n- 离线开始：{{outageStartedAt}}\n- 线路：{{targets}}'
        }
      }, null, 2),
      recovery: JSON.stringify({
        msgtype: 'markdown',
        markdown: {
          title: 'GBC 恢复：{{state}}',
          text: '### GBC 服务器恢复通知\n- 状态：{{state}}\n- 子服：{{serverId}}\n- 恢复时间：{{recoveredAt}}\n- 线路：{{targets}}'
        }
      }, null, 2)
    },
    feishu: {
      outage: JSON.stringify({
        msg_type: 'text',
        content: {
          text: '[GBC 告警] {{state}}\n子服：{{serverId}}\n离线开始：{{outageStartedAt}}\n线路：{{targets}}'
        }
      }, null, 2),
      recovery: JSON.stringify({
        msg_type: 'text',
        content: {
          text: '[GBC 恢复] {{state}}\n子服：{{serverId}}\n恢复时间：{{recoveredAt}}\n线路：{{targets}}'
        }
      }, null, 2)
    },
    wecom: {
      outage: JSON.stringify({
        msgtype: 'markdown',
        markdown: {
          content: '**[GBC 告警] {{state}}**\n> 子服：{{serverId}}\n> 离线开始：{{outageStartedAt}}\n> 线路：{{targets}}'
        }
      }, null, 2),
      recovery: JSON.stringify({
        msgtype: 'markdown',
        markdown: {
          content: '**[GBC 恢复] {{state}}**\n> 子服：{{serverId}}\n> 恢复时间：{{recoveredAt}}\n> 线路：{{targets}}'
        }
      }, null, 2)
    },
    discord: {
      outage: JSON.stringify({
        content: '**[GBC Alert] {{state}}**\nServer: `{{serverId}}`\nOutage Since: {{outageStartedAt}}\nTargets: {{targets}}'
      }, null, 2),
      recovery: JSON.stringify({
        content: '**[GBC Recovery] {{state}}**\nServer: `{{serverId}}`\nRecovered At: {{recoveredAt}}\nTargets: {{targets}}'
      }, null, 2)
    }
  };
  const webhookGenericTemplates = webhookPresetTemplates.generic;

  function fillGenericWebhookTemplates() {
    const presetKey = document.querySelector('#webhook-template-preset')?.value || 'generic';
    const preset = webhookPresetTemplates[presetKey] || webhookGenericTemplates;
    const outageNode = document.querySelector('#statusAlertWebhookOutageBody');
    const recoveryNode = document.querySelector('#statusAlertWebhookRecoveryBody');
    if (outageNode) {
      outageNode.value = preset.outage;
      outageNode.dispatchEvent(new Event('input', { bubbles: true }));
    }
    if (recoveryNode) {
      recoveryNode.value = preset.recovery;
      recoveryNode.dispatchEvent(new Event('input', { bubbles: true }));
    }
    setWebhookTestStatus('已填入预设模板，可按目标平台字段调整后保存。');
  }

  function renderWebhookVarsBar() {
    const list = document.querySelector('#webhook-tpl-vars');
    if (!list) return;
    list.textContent = '';
    webhookTemplateVars.forEach(([token, label]) => {
      const chip = document.createElement('button');
      chip.type = 'button';
      chip.className = 'mail-var-chip';
      chip.textContent = token;
      chip.title = `${translate(label)}: ${translate('点击插入')} ${token}`;
      chip.addEventListener('click', () => insertWebhookVariable(token));
      list.appendChild(chip);
    });
  }

  function insertWebhookVariable(token) {
    let target = lastWebhookFocusedInput;
    if (!target || target.closest('[hidden]')) {
      target = document.querySelector('#statusAlertWebhookOutageBody');
    }
    if (!target) return;
    const start = Number.isInteger(target.selectionStart) ? target.selectionStart : target.value.length;
    const end = Number.isInteger(target.selectionEnd) ? target.selectionEnd : target.value.length;
    target.value = target.value.slice(0, start) + token + target.value.slice(end);
    target.focus();
    const cursor = start + token.length;
    if (typeof target.setSelectionRange === 'function') target.setSelectionRange(cursor, cursor);
    target.dispatchEvent(new Event('input', { bubbles: true }));
  }

  const MAX_ANNOUNCEMENTS = 20;
  let announcementsState = [];

  function formatDatetimeLocalInput(raw) {
    const text = String(raw ?? '').trim();
    if (!text) return '';
    const parsed = new Date(text);
    if (Number.isNaN(parsed.getTime())) return '';
    const pad = n => String(n).padStart(2, '0');
    return `${parsed.getFullYear()}-${pad(parsed.getMonth() + 1)}-${pad(parsed.getDate())}T${pad(parsed.getHours())}:${pad(parsed.getMinutes())}`;
  }

  function parseDatetimeLocalToISO(raw) {
    const text = String(raw ?? '').trim();
    if (!text) return '';
    const parsed = new Date(text);
    return Number.isNaN(parsed.getTime()) ? text : parsed.toISOString();
  }

  function createAnnouncementID() {
    return `ann_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 8)}`;
  }

  function normalizeAnnouncementEntry(item = {}, idx = 0) {
    const level = ['info', 'success', 'warning', 'danger'].includes(String(item.level || '').toLowerCase())
      ? String(item.level).toLowerCase()
      : 'info';
    const displayScope = ['logged_in', 'all'].includes(String(item.displayScope || '').toLowerCase())
      ? String(item.displayScope).toLowerCase()
      : 'logged_in';
    return {
      id: String(item.id || '').trim() || `ann-${idx + 1}`,
      enabled: item.enabled !== false,
      title: String(item.title || ''),
      content: String(item.content || ''),
      level,
      displayScope,
      pinned: Boolean(item.pinned),
      startAt: String(item.startAt || ''),
      endAt: String(item.endAt || '')
    };
  }

  function parseAnnouncementsConfig(raw) {
    if (Array.isArray(raw)) {
      return raw.slice(0, MAX_ANNOUNCEMENTS).map((entry, idx) => normalizeAnnouncementEntry(entry, idx));
    }
    const text = String(raw || '').trim();
    if (!text) return [];
    try {
      const parsed = JSON.parse(text);
      if (Array.isArray(parsed)) {
        return parsed.slice(0, MAX_ANNOUNCEMENTS).map((entry, idx) => normalizeAnnouncementEntry(entry, idx));
      }
    } catch {
      // ignore invalid json
    }
    return [];
  }

  function syncAnnouncementsHidden() {
    const hidden = document.querySelector('#announcements');
    const serialized = JSON.stringify(announcementsState.map(item => ({
      id: item.id,
      enabled: Boolean(item.enabled),
      title: String(item.title || '').trim(),
      content: String(item.content || '').trim(),
      level: item.level || 'info',
      displayScope: item.displayScope || 'logged_in',
      pinned: Boolean(item.pinned),
      startAt: String(item.startAt || '').trim(),
      endAt: String(item.endAt || '').trim()
    })));
    if (hidden) hidden.value = serialized;
    const hint = document.querySelector('#announcementCountHint');
    if (hint) {
      hint.textContent = translate(`已配置 ${announcementsState.length} 条公告（最多 ${MAX_ANNOUNCEMENTS} 条）`);
    }
    const addBtn = document.querySelector('#addAnnouncementButton');
    if (addBtn) {
      addBtn.disabled = announcementsState.length >= MAX_ANNOUNCEMENTS;
    }
  }

  function renderAnnouncementEditor() {
    const container = document.querySelector('#announcementListEditor');
    if (!container) return;
    container.textContent = '';
    if (!announcementsState.length) {
      const empty = document.createElement('p');
      empty.className = 'announcement-editor-empty';
      empty.textContent = translate('暂未添加公告，点击上方“新增公告”创建第一条公告。');
      container.appendChild(empty);
      syncAnnouncementsHidden();
      return;
    }
    announcementsState.forEach((item, index) => {
      const card = document.createElement('div');
      card.className = `announcement-editor-card${item.enabled ? '' : ' is-disabled'}`;

      const head = document.createElement('div');
      head.className = 'announcement-editor-card-head';

      const meta = document.createElement('div');
      meta.className = 'announcement-editor-card-meta';

      const idxBadge = document.createElement('span');
      idxBadge.className = 'announcement-editor-index';
      idxBadge.textContent = `#${index + 1}`;
      meta.appendChild(idxBadge);

      const enabledLabel = document.createElement('label');
      enabledLabel.className = 'announcement-editor-flag';
      const enabledInput = document.createElement('input');
      enabledInput.type = 'checkbox';
      enabledInput.checked = Boolean(item.enabled);
      enabledInput.addEventListener('change', () => {
        item.enabled = enabledInput.checked;
        card.classList.toggle('is-disabled', !item.enabled);
        syncAnnouncementsHidden();
      });
      const enabledText = document.createElement('span');
      enabledText.textContent = translate('启用');
      enabledLabel.append(enabledInput, enabledText);
      meta.appendChild(enabledLabel);

      const pinnedLabel = document.createElement('label');
      pinnedLabel.className = 'announcement-editor-flag';
      const pinnedInput = document.createElement('input');
      pinnedInput.type = 'checkbox';
      pinnedInput.checked = Boolean(item.pinned);
      pinnedInput.addEventListener('change', () => {
        item.pinned = pinnedInput.checked;
        syncAnnouncementsHidden();
      });
      const pinnedText = document.createElement('span');
      pinnedText.textContent = translate('置顶');
      pinnedLabel.append(pinnedInput, pinnedText);
      meta.appendChild(pinnedLabel);

      const actions = document.createElement('div');
      actions.className = 'announcement-editor-actions';

      const moveUpBtn = document.createElement('button');
      moveUpBtn.type = 'button';
      moveUpBtn.className = 'admin-button secondary small';
      moveUpBtn.textContent = translate('上移');
      moveUpBtn.disabled = index === 0;
      moveUpBtn.addEventListener('click', () => {
        if (index <= 0) return;
        const [moved] = announcementsState.splice(index, 1);
        announcementsState.splice(index - 1, 0, moved);
        renderAnnouncementEditor();
      });

      const moveDownBtn = document.createElement('button');
      moveDownBtn.type = 'button';
      moveDownBtn.className = 'admin-button secondary small';
      moveDownBtn.textContent = translate('下移');
      moveDownBtn.disabled = index === announcementsState.length - 1;
      moveDownBtn.addEventListener('click', () => {
        if (index >= announcementsState.length - 1) return;
        const [moved] = announcementsState.splice(index, 1);
        announcementsState.splice(index + 1, 0, moved);
        renderAnnouncementEditor();
      });

      const removeBtn = document.createElement('button');
      removeBtn.type = 'button';
      removeBtn.className = 'admin-button danger small';
      removeBtn.textContent = translate('删除');
      removeBtn.addEventListener('click', () => {
        announcementsState.splice(index, 1);
        renderAnnouncementEditor();
      });

      actions.append(moveUpBtn, moveDownBtn, removeBtn);
      head.append(meta, actions);

      const grid = document.createElement('div');
      grid.className = 'announcement-editor-grid';

      const makeField = (labelText, control, wide = false) => {
        const wrap = document.createElement('div');
        wrap.className = wide ? 'admin-field wide' : 'admin-field';
        const lbl = document.createElement('label');
        lbl.textContent = translate(labelText);
        wrap.append(lbl, control);
        return wrap;
      };

      const titleInput = document.createElement('input');
      titleInput.type = 'text';
      titleInput.maxLength = 120;
      titleInput.value = item.title || '';
      titleInput.placeholder = translate('例如：服务器例行维护通知');
      titleInput.addEventListener('input', () => {
        item.title = titleInput.value;
        syncAnnouncementsHidden();
      });

      const levelSelect = document.createElement('select');
      [
        ['info', '普通通知 (info)'],
        ['success', '更新喜讯 (success)'],
        ['warning', '重要提醒 (warning)'],
        ['danger', '紧急公告 (danger)']
      ].forEach(([val, text]) => {
        const opt = document.createElement('option');
        opt.value = val;
        opt.textContent = translate(text);
        levelSelect.appendChild(opt);
      });
      levelSelect.value = item.level || 'info';
      levelSelect.addEventListener('change', () => {
        item.level = levelSelect.value;
        syncAnnouncementsHidden();
      });

      const scopeSelect = document.createElement('select');
      [
        ['logged_in', '仅玩家登录后显示（默认）'],
        ['all', '全部页面显示（含未登录登录页）']
      ].forEach(([val, text]) => {
        const opt = document.createElement('option');
        opt.value = val;
        opt.textContent = translate(text);
        scopeSelect.appendChild(opt);
      });
      scopeSelect.value = item.displayScope || 'logged_in';
      scopeSelect.addEventListener('change', () => {
        item.displayScope = scopeSelect.value;
        syncAnnouncementsHidden();
      });

      const startInput = document.createElement('input');
      startInput.type = 'datetime-local';
      startInput.value = formatDatetimeLocalInput(item.startAt);
      startInput.addEventListener('change', () => {
        item.startAt = parseDatetimeLocalToISO(startInput.value);
        syncAnnouncementsHidden();
      });

      const endInput = document.createElement('input');
      endInput.type = 'datetime-local';
      endInput.value = formatDatetimeLocalInput(item.endAt);
      endInput.addEventListener('change', () => {
        item.endAt = parseDatetimeLocalToISO(endInput.value);
        syncAnnouncementsHidden();
      });

      const contentInput = document.createElement('textarea');
      contentInput.rows = 3;
      contentInput.maxLength = 4000;
      contentInput.value = item.content || '';
      contentInput.placeholder = translate('支持多行文本与 http(s):// 链接，保存并修改内容后玩家端将重新弹出一次');
      contentInput.addEventListener('input', () => {
        item.content = contentInput.value;
        syncAnnouncementsHidden();
      });

      grid.append(
        makeField('公告标题', titleInput, true),
        makeField('公告级别', levelSelect),
        makeField('显示范围', scopeSelect),
        makeField('生效开始时间（可选）', startInput),
        makeField('生效结束时间（可选）', endInput),
        makeField('公告正文', contentInput, true)
      );

      card.append(head, grid);
      container.appendChild(card);
    });
    syncAnnouncementsHidden();
  }

  function addAnnouncementItem() {
    if (announcementsState.length >= MAX_ANNOUNCEMENTS) {
      setMessage(translate('公告数量不能超过 20 条'));
      return;
    }
    announcementsState.push({
      id: createAnnouncementID(),
      enabled: true,
      title: '',
      content: '',
      level: 'info',
      displayScope: 'logged_in',
      pinned: false,
      startAt: '',
      endAt: ''
    });
    renderAnnouncementEditor();
  }

  function fillConfig(values = {}) {
    loadedAdminUsername = String(values.adminUsername || '').trim();
    const currentPasswordInput = document.querySelector('#adminCurrentPassword');
    const currentTotpInput = document.querySelector('#adminCurrentTotpCode');
    if (currentPasswordInput) currentPasswordInput.value = '';
    if (currentTotpInput) currentTotpInput.value = '';
    form?.querySelectorAll('[data-key]').forEach(input => {
      const key = input.dataset.key;
      if (key === 'statusServers' || key === 'statusAPIs' || key === 'mailTemplates' || key === 'announcements') return;
      if (input.type === 'checkbox') {
        input.checked = values[key] === true || String(values[key]).toLowerCase() === 'true';
        return;
      }
      if (['adminPassword', 'adminTOTPSecret', 'mailPassword', 'portWebhookSecret', 'statusAlertWebhookURL', 'statusAlertWebhookHeaders'].includes(key)) {
        input.value = '';
        if (key === 'portWebhookSecret') input.type = 'password';
        return;
      }
      if (input.type === 'datetime-local') {
        const raw = String(values[key] ?? '').trim();
        if (!raw) {
          input.value = '';
        } else {
          const parsed = new Date(raw);
          if (Number.isNaN(parsed.getTime())) {
            input.value = '';
          } else {
            const pad = n => String(n).padStart(2, '0');
            input.value = `${parsed.getFullYear()}-${pad(parsed.getMonth() + 1)}-${pad(parsed.getDate())}T${pad(parsed.getHours())}:${pad(parsed.getMinutes())}`;
          }
        }
        return;
      }
      if (values[key] !== undefined) input.value = String(values[key]);
    });
    renderStatusList('statusServers', values.statusServers);
    renderStatusList('statusAPIs', values.statusAPIs);
    announcementsState = parseAnnouncementsConfig(values.announcements);
    renderAnnouncementEditor();
    mailTemplatesState = parseMailTemplatesConfig(values.mailTemplates);
    renderMailTemplateEditor();
    renderWebhookVarsBar();
    const password = form?.querySelector('[data-key="adminPassword"]');
    const totp = form?.querySelector('[data-key="adminTOTPSecret"]');
    const mail = form?.querySelector('[data-key="mailPassword"]');
    const portWebhookSecret = form?.querySelector('[data-key="portWebhookSecret"]');
    if (password) password.placeholder = translate(values.adminPasswordConfigured ? '留空表示不修改' : '请设置管理员密码');
    if (totp) totp.placeholder = translate(values.adminTOTPConfigured ? '留空表示不修改' : '请填写 TOTP 密钥');
    if (mail) mail.placeholder = translate(values.mailPasswordConfigured ? '留空表示不修改' : 'SMTP 密码');
    if (portWebhookSecret) portWebhookSecret.placeholder = translate(values.portWebhookSecretConfigured ? '已配置，留空表示不修改' : '请设置或点击随机生成密钥');
    const webhook = form?.querySelector('[data-key="statusAlertWebhookURL"]');
    if (webhook) webhook.placeholder = translate(values.statusAlertWebhookConfigured ? '已配置，留空表示不修改' : 'https://example.com/webhook');
    const webhookHeaders = form?.querySelector('[data-key="statusAlertWebhookHeaders"]');
    if (webhookHeaders) {
      webhookHeaders.placeholder = translate(values.statusAlertWebhookHeadersConfigured
        ? '已配置，留空表示不修改；清空请填 {}'
        : '支持 JSON 对象或每行 Key: Value，例如 Authorization: Bearer token（清空请填 {}）');
    }
    const webhookSecret = form?.querySelector('[data-key="statusAlertWebhookSecret"]');
    if (webhookSecret) {
      webhookSecret.placeholder = translate(values.statusAlertWebhookSecretConfigured
        ? '已配置，留空表示不修改'
        : '留空表示不修改；配置后自动计算 HMAC-SHA256 签名');
    }
    const lastDeliveryNode = document.querySelector('#webhook-last-delivery');
    if (lastDeliveryNode) {
      const last = values.lastAlertDelivery;
      if (last && last.at) {
        const ts = new Date(Number(last.at)).toLocaleString();
        const statusPart = last.delivered
          ? `${translate('成功')}（HTTP ${last.webhookStatusCode || 200}）`
          : `${translate('失败')}（${last.lastError || `HTTP ${last.webhookStatusCode || 0}`}）`;
        const serverPart = last.serverId ? ` · ${last.serverId}` : '';
        lastDeliveryNode.textContent = `${translate('最近告警投递')}：${last.event || '-'}${serverPart} · ${statusPart} · ${ts}`;
        lastDeliveryNode.hidden = false;
      } else {
        lastDeliveryNode.textContent = '';
        lastDeliveryNode.hidden = true;
      }
    }
    setWebhookTestStatus('');
    syncFeatureToggles();
  }

  function isConfigToggleEnabled(key) {
    const toggle = form?.querySelector(`[data-key="${key}"]`);
    if (!toggle) return false;
    if (toggle.type === 'checkbox') return Boolean(toggle.checked);
    return String(toggle.value || '').trim().toLowerCase() === 'true';
  }

  function syncFeatureToggles() {
    form?.querySelectorAll('[data-feature-card]').forEach(card => {
      const key = card.dataset.featureCard;
      card.classList.toggle('is-enabled', isConfigToggleEnabled(key));
    });
    form?.querySelectorAll('[data-toggle-body]').forEach(body => {
      const key = body.dataset.toggleBody;
      const enabled = isConfigToggleEnabled(key);
      const wasHidden = body.hidden;
      body.hidden = !enabled;
      if (key === 'mailEnabled' && enabled && wasHidden) {
        scheduleMailPreview(true);
      }
    });

    // 跨模块联动：SMTP 邮件服务、服务器状态告警与邮件模板场景选项卡
    const mailEnabled = isConfigToggleEnabled('mailEnabled');
    const statusMonitorEnabled = isConfigToggleEnabled('statusMonitorEnabled');
    const statusAlertEmailEnabled = isConfigToggleEnabled('statusAlertEmailEnabled');
    const statusAlertWebhookEnabled = isConfigToggleEnabled('statusAlertWebhookEnabled');
    const statusAlertRecoveryEnabled = isConfigToggleEnabled('statusAlertRecoveryEnabled');

    const emailAlertCard = form?.querySelector('#statusAlertSettings');
    if (emailAlertCard) {
      emailAlertCard.hidden = !mailEnabled;
    }

    const effectiveEmailAlert = mailEnabled && statusAlertEmailEnabled;
    const recoveryCard = form?.querySelector('[data-feature-card="statusAlertRecoveryEnabled"]');
    if (recoveryCard) {
      recoveryCard.hidden = !(effectiveEmailAlert || statusAlertWebhookEnabled);
    }

    const showStatusOutageTab = mailEnabled && statusMonitorEnabled && statusAlertEmailEnabled;
    const showStatusRecoveryTab = showStatusOutageTab && statusAlertRecoveryEnabled;
    const outageTab = form?.querySelector('[data-mail-scene="statusOutage"]');
    const recoveryTab = form?.querySelector('[data-mail-scene="statusRecovery"]');
    if (outageTab) outageTab.hidden = !showStatusOutageTab;
    if (recoveryTab) recoveryTab.hidden = !showStatusRecoveryTab;
    if ((activeMailScene === 'statusOutage' && !showStatusOutageTab)
      || (activeMailScene === 'statusRecovery' && !showStatusRecoveryTab)) {
      readMailEditorIntoState();
      activeMailScene = 'register';
      renderMailTemplateEditor();
      if (mailEnabled) {
        scheduleMailPreview(true);
      }
    }
  }

  function formatPluginTimestamp(ms) {
    if (!ms || Number.isNaN(Number(ms))) return '';
    try {
      const locale = window.GBCI18N?.locale?.() || 'zh-CN';
      return new Date(Number(ms)).toLocaleString(locale, { hour12: false });
    } catch (_) {
      return '';
    }
  }

  let lastPluginListenerContainer = null;
  let lastPluginListenerItems = null;

  function updatePluginGlobalAlertBanner(items) {
    const banner = document.querySelector('#plugin-global-alert-banner');
    if (!banner) return;
    const list = Array.isArray(items) ? items : [];
    const failed = list.filter(item => item && !item.ready);
    if (!failed.length) {
      banner.hidden = true;
      banner.textContent = '';
      banner.classList.remove('is-danger');
      return;
    }
    const hasAlert = failed.some(item => item.alertSent);
    const allWaitingHandshake = failed.every(item => item.listening && !item.lastError);
    banner.hidden = false;
    banner.classList.toggle('is-danger', hasAlert);
    banner.textContent = '';
    const title = document.createElement('strong');
    title.textContent = hasAlert
      ? '内网插件告警：'
      : (allWaitingHandshake ? '等待 MC 插件握手：' : '内网插件监听后台重试中：');
    const detail = document.createElement('span');
    const sep = window.GBCI18N?.getLanguage?.() === 'en' ? '; ' : '；';
    failed.forEach((item, idx) => {
      if (idx > 0) detail.append(document.createTextNode(sep));
      const nameSpan = document.createElement('span');
      nameSpan.textContent = item.name || item.key || '插件端口';
      detail.append(nameSpan);
      if (item.address) detail.append(document.createTextNode(` (${item.address})`));
      if (item.lastError) {
        detail.append(document.createTextNode(' — '));
        const errSpan = document.createElement('span');
        errSpan.textContent = item.lastError;
        detail.append(errSpan);
      } else if (item.listening) {
        detail.append(document.createTextNode(' — '));
        const waitSpan = document.createElement('span');
        waitSpan.textContent = '监听中 · 等待 MC 握手';
        detail.append(waitSpan);
      }
    });
    const suffixSpan = document.createElement('span');
    suffixSpan.textContent = allWaitingHandshake ? '（Web 服务正常，握手成功后自动就绪）' : '（Web 服务正常，后台每 15 秒自动重试）';
    detail.append(suffixSpan);
    banner.append(title, detail);
  }

  window.renderPluginListenerStatuses = function renderPluginListenerStatuses(container, items) {
    const list = Array.isArray(items) ? items : [];
    lastPluginListenerContainer = container || lastPluginListenerContainer;
    lastPluginListenerItems = list;
    updatePluginGlobalAlertBanner(list);
    if (!container) return;
    container.textContent = '';
    if (!list.length) {
      container.hidden = true;
      return;
    }
    container.hidden = false;
    for (const item of list) {
      if (!item) continue;
      const card = document.createElement('div');
      const stateClass = item.ready ? 'is-ready' : (item.alertSent ? 'is-alert' : 'is-retrying');
      card.className = `plugin-listener-card ${stateClass}`;

      const head = document.createElement('div');
      head.className = 'plugin-listener-head';
      const title = document.createElement('strong');
      title.textContent = item.name || item.key || '插件监听';
      const badge = document.createElement('span');
      badge.className = `plugin-listener-badge ${stateClass}`;
      if (item.ready) {
        badge.textContent = '已就绪';
      } else if (item.listening) {
        badge.textContent = item.alertSent ? '监听中 · 等待 MC 握手（已告警）' : '监听中 · 等待 MC 握手';
      } else {
        badge.textContent = item.alertSent ? '未就绪 · 已触发告警' : '未就绪 · 每 15 秒重试';
      }
      head.append(title, badge);
      card.append(head);

      const meta = document.createElement('div');
      meta.className = 'plugin-listener-meta';
      const addrText = item.address ? `监听地址：${item.address}` : '监听地址未配置';
      let timeText = '';
      if (item.ready) {
        if (item.lastHandshakeAt) timeText = `MC 已握手于 ${formatPluginTimestamp(item.lastHandshakeAt)}`;
        else if (item.readyAt) timeText = `就绪于 ${formatPluginTimestamp(item.readyAt)}`;
      } else if (item.lastHandshakeAt) {
        timeText = `上次握手于 ${formatPluginTimestamp(item.lastHandshakeAt)}`;
      } else if (item.failedSince) {
        timeText = item.listening
          ? `等待始于 ${formatPluginTimestamp(item.failedSince)}`
          : `异常始于 ${formatPluginTimestamp(item.failedSince)}`;
      }
      const metaParts = [addrText];
      if (timeText) metaParts.push(timeText);
      if (item.serverVersion) metaParts.push(item.serverVersion);
      if (item.pluginVersion) metaParts.push(`GBCPlugin v${item.pluginVersion}`);
      metaParts.forEach((part, idx) => {
        if (idx > 0) meta.append(document.createTextNode(' · '));
        const span = document.createElement('span');
        span.textContent = part;
        meta.append(span);
      });
      card.append(meta);

      if (!item.ready && item.lastError) {
        const errLine = document.createElement('div');
        errLine.className = 'plugin-listener-error';
        errLine.textContent = `最近错误：${item.lastError}`;
        card.append(errLine);
      }
      container.append(card);
    }
  };

  async function loadConfig() {
    const result = await requestConfig('GET');
    fillConfig(result.config || {});
    syncServiceControlButtons(result.serviceControl);
    window.renderPluginListenerStatuses?.(document.querySelector('#config-plugin-listener-status'), result.pluginListeners);
    await refreshTOTPState();
    try {
      const updateResult = await requestUpdate('status');
      renderUpdateStatus(updateResult.update);
      if (updateResult.update?.updating && !updateResumePollTimer) {
        updateResumePollTimer = setInterval(async () => {
          try {
            const next = await requestUpdate('status');
            if (next.update) {
              renderUpdateStatus(next.update);
              if (!next.update.updating && next.update.updateStage !== 'restarting') {
                clearInterval(updateResumePollTimer);
                updateResumePollTimer = null;
              }
            }
          } catch (_) {
            clearInterval(updateResumePollTimer);
            updateResumePollTimer = null;
          }
        }, 1000);
      }
    } catch (_) {}
    await loadBackupList();
    await loadSecurityLockouts();
    if (status) status.textContent = '管理员配置已从数据库读取。';
  }

  window.loadAdminConfig = async () => {
    try {
      await loadConfig();
    } catch (error) {
      setMessage(error.message);
      if (/会话/.test(error.message)) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
    }
  };

  form?.addEventListener('submit', async event => {
    event.preventDefault();
    setMessage('');
    syncStatusList('statusServers');
    syncStatusList('statusAPIs');
    syncAnnouncementsHidden();
    readMailEditorIntoState();
    const values = {};
    form.querySelectorAll('[data-key]').forEach(input => {
      const key = input.dataset.key;
      if (key === 'adminTOTPSecret' || readOnlyPathConfigKeys.has(key)) return;
      if (key === 'adminPassword' || key === 'mailPassword') {
        if (input.value !== '') values[key] = input.value;
        return;
      }
      if (key === 'statusAlertWebhookURL' || key === 'statusAlertWebhookHeaders') {
        if (input.value.trim() !== '') values[key] = input.value;
        return;
      }
      if (key === 'portWebhookSecret') {
        if (input.value.trim() !== '') values[key] = input.value.trim();
        return;
      }
      if (input.type === 'checkbox') {
        values[key] = String(input.checked);
        return;
      }
      if (input.type === 'datetime-local') {
        const raw = input.value.trim();
        if (!raw) {
          if (clearableConfigKeys.has(key)) values[key] = '';
        } else {
          const parsed = new Date(raw);
          values[key] = Number.isNaN(parsed.getTime()) ? raw : parsed.toISOString();
        }
        return;
      }
      if (input.value !== '' || clearableConfigKeys.has(key)) values[key] = input.value;
    });
    const extra = {};
    const changingCredentials = Boolean(values.adminPassword) ||
      (values.adminUsername !== undefined && String(values.adminUsername).trim() !== loadedAdminUsername);
    if (changingCredentials) {
      const currentPassword = document.querySelector('#adminCurrentPassword')?.value || '';
      const currentTotpCode = document.querySelector('#adminCurrentTotpCode')?.value?.trim() || '';
      if (!currentPassword) {
        setMessage('修改管理员账户或密码时必须填写当前管理员密码');
        return;
      }
      extra.currentPassword = currentPassword;
      if (currentTotpCode) extra.currentTotpCode = currentTotpCode;
    }
    const button = form.querySelector('[type="submit"]');
    button.disabled = true;
    try {
      const result = await requestConfig('PUT', values, extra);
      fillConfig(result.config || {});
      syncServiceControlButtons(result.serviceControl);
      setMessage(result.reloadRequired
        ? '配置已保存。监听和插件设置需重新加载服务后生效。'
        : '配置已保存。');
    } catch (error) {
      setMessage(error.message);
      if (/会话/.test(error.message)) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#refreshButton')?.addEventListener('click', () => window.loadAdminConfig());
  document.querySelector('#logoutButton')?.addEventListener('click', () => window.logout?.());
  document.querySelector('#checkUpdateNowButton')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    const statusEl = document.querySelector('#updateCheckStatus');
    if (statusEl) statusEl.textContent = '正在向 GitHub 检测最新版本...';
    try {
      const result = await requestUpdate('check');
      renderUpdateStatus(result.update);
    } catch (error) {
      if (statusEl) statusEl.textContent = `检测失败：${error.message}`;
    } finally {
      button.disabled = false;
    }
  });

  async function requestBackups(action, payload) {
    const response = await fetch(`/api/admin/backups/${action}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify(payload || {})
    });
    return responseJSON(response, '操作数据库备份失败');
  }

  function formatBackupSize(bytes) {
    const size = Number(bytes) || 0;
    if (size < 1024) return `${size} B`;
    if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
    return `${(size / (1024 * 1024)).toFixed(2)} MB`;
  }

  function formatBackupTime(ms) {
    if (!ms) return '-';
    try {
      const locale = window.GBCI18N?.locale?.() || 'zh-CN';
      return new Date(ms).toLocaleString(locale, { hour12: false });
    } catch (_) {
      return String(ms);
    }
  }

  function renderBackupList(data) {
    const statusEl = document.querySelector('#dbBackupStatus');
    const listEl = document.querySelector('#dbBackupList');
    const items = Array.isArray(data?.items) ? data.items : [];
    if (statusEl) {
      const parts = [translate(`共 ${items.length} 份备份`)];
      if (data?.backupDir) parts.push(translate(`目录：${data.backupDir}`));
      if (data?.lastError) parts.push(translate(`最近出错：${data.lastError}`));
      statusEl.textContent = parts.join(' · ');
    }
    if (!listEl) return;
    listEl.textContent = '';
    if (items.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'admin-muted';
      empty.textContent = '暂无数据库备份，点击“立即备份”可立刻生成一份 ZIP 快照。';
      listEl.appendChild(empty);
      return;
    }
    items.forEach(item => {
      const row = document.createElement('div');
      row.className = 'db-backup-row';

      const meta = document.createElement('div');
      meta.className = 'db-backup-meta';
      const nameEl = document.createElement('strong');
      nameEl.textContent = item.filename;
      const subEl = document.createElement('span');
      subEl.className = 'admin-muted';
      subEl.textContent = `${formatBackupSize(item.sizeBytes)} · ${formatBackupTime(item.createdAt)}`;
      meta.appendChild(nameEl);
      meta.appendChild(subEl);

      const actions = document.createElement('div');
      actions.className = 'db-backup-actions';

      const downloadBtn = document.createElement('button');
      downloadBtn.type = 'button';
      downloadBtn.className = 'admin-button secondary';
      downloadBtn.textContent = '下载';
      downloadBtn.addEventListener('click', async () => {
        downloadBtn.disabled = true;
        try {
          const resp = await fetch('/api/admin/backups/download', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
            body: JSON.stringify({ filename: item.filename })
          });
          if (!resp.ok) {
            const errData = await resp.json().catch(() => ({}));
            throw new Error(errData.message || '下载备份失败');
          }
          const blob = await resp.blob();
          const url = URL.createObjectURL(blob);
          const link = document.createElement('a');
          link.href = url;
          link.download = item.filename;
          document.body.appendChild(link);
          link.click();
          link.remove();
          setTimeout(() => URL.revokeObjectURL(url), 1000);
        } catch (error) {
          setMessage(error.message);
        } finally {
          downloadBtn.disabled = false;
        }
      });

      const deleteBtn = document.createElement('button');
      deleteBtn.type = 'button';
      deleteBtn.className = 'admin-button danger';
      deleteBtn.textContent = '删除';
      deleteBtn.addEventListener('click', async () => {
        const confirmed = typeof window.confirmAdminAction === 'function'
          ? await window.confirmAdminAction({ title: '删除数据库备份', message: `确定永久删除备份文件 ${item.filename}？`, confirmText: '删除', tone: 'danger' })
          : window.confirm(`确定永久删除备份文件 ${item.filename}？`);
        if (!confirmed) return;
        deleteBtn.disabled = true;
        try {
          const result = await requestBackups('delete', { filename: item.filename });
          renderBackupList(result);
          setMessage(result.message || '备份已删除');
        } catch (error) {
          setMessage(error.message);
        } finally {
          deleteBtn.disabled = false;
        }
      });

      const restoreBtn = document.createElement('button');
      restoreBtn.type = 'button';
      restoreBtn.className = 'admin-button secondary';
      restoreBtn.textContent = '恢复';
      restoreBtn.addEventListener('click', async () => {
        const confirmed = typeof window.confirmAdminAction === 'function'
          ? await window.confirmAdminAction({
            title: '恢复备份数据',
            message: `确定从 ${item.filename} 恢复数据？恢复前会自动备份当前完整数据，完成后服务将自动重载。`,
            confirmText: '确认恢复',
            tone: 'danger'
          })
          : window.confirm(`确定从 ${item.filename} 恢复数据？恢复前会自动备份当前完整数据并自动重载服务。`);
        if (!confirmed) return;
        restoreBtn.disabled = true;
        try {
          const result = await requestBackups('import', { filename: item.filename });
          setMessage(result.message || '备份已提交恢复，正在重载服务...');
          setTimeout(() => window.location.reload(), 2500);
        } catch (error) {
          setMessage(error.message);
          restoreBtn.disabled = false;
        }
      });

      actions.appendChild(downloadBtn);
      actions.appendChild(restoreBtn);
      actions.appendChild(deleteBtn);
      row.appendChild(meta);
      row.appendChild(actions);
      listEl.appendChild(row);
    });
  }

  async function loadBackupList() {
    const statusEl = document.querySelector('#dbBackupStatus');
    try {
      const result = await requestBackups('list');
      renderBackupList(result);
    } catch (error) {
      if (statusEl) statusEl.textContent = `加载备份列表失败：${error.message}`;
    }
  }

  document.querySelector('#createDbBackupNowButton')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    const statusEl = document.querySelector('#dbBackupStatus');
    if (statusEl) statusEl.textContent = '正在创建在线热备 ZIP...';
    try {
      const result = await requestBackups('create');
      renderBackupList(result);
      setMessage(result.message || '数据库备份已创建');
    } catch (error) {
      setMessage(error.message);
      if (statusEl) statusEl.textContent = `创建备份失败：${error.message}`;
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#applyUpdateNowButton')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const previousVersion = latestUpdateInfo?.currentVersion || '';
    const targetTag = latestUpdateInfo?.latestTag || '最新版本';
    const assetName = latestUpdateInfo?.assetName || '';
    const confirmed = typeof window.confirmAdminAction === 'function'
      ? await window.confirmAdminAction({
        title: '确认手动更新服务',
        message: `即将下载 ${targetTag}${assetName ? ` (${assetName})` : ''}，校验 SHA256SUMS.txt 后替换当前服务端程序并自动重启。是否继续？`,
        confirmText: '立即更新',
        tone: 'danger'
      })
      : window.confirm(`即将下载 ${targetTag} 并校验 SHA256 后替换程序并重启，是否继续？`);
    if (!confirmed) return;
    button.disabled = true;
    const statusEl = document.querySelector('#updateCheckStatus');
    if (statusEl) statusEl.textContent = `正在启动更新至 ${targetTag}...`;
    try {
      const result = await requestUpdate('apply');
      if (result.update) renderUpdateStatus(result.update);
      setMessage(result.message || `已开始下载并校验 ${targetTag}，完成后将自动重启`);
      let polls = 0;
      const timer = setInterval(async () => {
        polls += 1;
        if (polls > 360) {
          clearInterval(timer);
          button.disabled = false;
          if (statusEl) statusEl.textContent = '等待服务重启超时，请手动刷新页面确认版本';
          return;
        }
        try {
          const resp = await fetch('/api/admin/update', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
            body: JSON.stringify({ action: 'status' })
          });
          if (resp.status === 401) {
            clearInterval(timer);
            const doneMsg = '新版本服务已重启就绪，正在刷新页面重新登录...';
            if (statusEl) statusEl.textContent = doneMsg;
            setMessage(doneMsg);
            setTimeout(() => window.location.reload(), 1200);
            return;
          }
          if (!resp.ok) {
            if (statusEl) statusEl.textContent = `服务正在重启至 ${targetTag}，请稍候...`;
            return;
          }
          const next = await resp.json();
          if (next.update) {
            renderUpdateStatus(next.update);
            if (!next.update.updating) {
              const msg = String(next.update.updateMessage || '');
              if (msg.startsWith('更新失败') || msg.includes('自动重启失败')) {
                clearInterval(timer);
                button.disabled = false;
                setMessage(msg);
                return;
              }
              const versionChanged = Boolean(previousVersion && next.update.currentVersion && next.update.currentVersion !== previousVersion);
              const reachedLatest = Boolean(next.update.currentVersion && next.update.latestVersion && next.update.currentVersion === next.update.latestVersion);
              if (versionChanged || reachedLatest) {
                clearInterval(timer);
                setMessage(`已成功更新到 v${next.update.currentVersion}，正在刷新页面...`);
                setTimeout(() => window.location.reload(), 1200);
              }
            }
          }
        } catch (_) {
          if (statusEl) statusEl.textContent = `服务正在重启至 ${targetTag}，请稍候...`;
        }
      }, 1000);
    } catch (error) {
      setMessage(error.message);
      if (statusEl) statusEl.textContent = `更新失败：${error.message}`;
      button.disabled = false;
    }
  });

  document.querySelector('#exportDbBackupButton')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    try {
      const resp = await fetch('/api/admin/backups/export', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
        body: JSON.stringify({ dbOnly: false })
      });
      if (!resp.ok) {
        const errData = await resp.json().catch(() => ({}));
        throw new Error(errData.message || '导出完整备份失败');
      }
      const disposition = resp.headers.get('Content-Disposition') || '';
      const match = /filename="([^"]+)"/.exec(disposition);
      const filename = match ? match[1] : `gbcserver-export-full-${Date.now()}.zip`;
      const blob = await resp.blob();
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url;
      link.download = filename;
      document.body.appendChild(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      setMessage(`完整备份已导出：${filename}`);
    } catch (error) {
      setMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });

  const importBackupFileInput = document.querySelector('#importDbBackupFile');
  document.querySelector('#importDbBackupButton')?.addEventListener('click', () => {
    if (importBackupFileInput) {
      importBackupFileInput.value = '';
      importBackupFileInput.click();
    }
  });

  importBackupFileInput?.addEventListener('change', async () => {
    const file = importBackupFileInput.files && importBackupFileInput.files[0];
    if (!file) return;
    const confirmed = typeof window.confirmAdminAction === 'function'
      ? await window.confirmAdminAction({
        title: '确认导入备份文件',
        message: `即将导入 ${file.name}（${formatBackupSize(file.size)}）。导入前将自动备份当前完整数据，校验通过后自动重载服务。`,
        confirmText: '确认导入',
        tone: 'danger'
      })
      : window.confirm(`即将导入 ${file.name}，导入前会自动备份当前数据并重载服务，是否继续？`);
    if (!confirmed) {
      importBackupFileInput.value = '';
      return;
    }
    const importBtn = document.querySelector('#importDbBackupButton');
    const statusEl = document.querySelector('#dbBackupStatus');
    if (importBtn) importBtn.disabled = true;
    if (statusEl) statusEl.textContent = `正在上传并校验 ${file.name}...`;
    try {
      const formData = new FormData();
      formData.append('file', file);
      const resp = await fetch('/api/admin/backups/import', {
        method: 'POST',
        headers: { 'X-Admin-Session': currentSession() },
        body: formData
      });
      const result = await responseJSON(resp, '导入备份失败');
      setMessage(result.message || '备份导入成功，正在重载服务...');
      if (statusEl) statusEl.textContent = result.message || '备份导入成功，正在重载服务...';
      setTimeout(() => window.location.reload(), 2500);
    } catch (error) {
      setMessage(error.message);
      if (statusEl) statusEl.textContent = `导入失败：${error.message}`;
      if (importBtn) importBtn.disabled = false;
    } finally {
      importBackupFileInput.value = '';
    }
  });

  document.querySelector('#refreshDbBackupListButton')?.addEventListener('click', () => loadBackupList());
  document.querySelector('#generatePortWebhookSecretButton')?.addEventListener('click', async () => {
    const input = form?.querySelector('[data-key="portWebhookSecret"]');
    if (!input) return;
    let secret = '';
    if (window.crypto?.getRandomValues) {
      const bytes = new Uint8Array(24);
      window.crypto.getRandomValues(bytes);
      secret = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
    } else {
      secret = `${Date.now().toString(16)}${Math.random().toString(16).slice(2)}${Math.random().toString(16).slice(2)}`.slice(0, 48);
    }
    input.type = 'text';
    input.value = secret;
    try {
      await navigator.clipboard?.writeText(secret);
      setMessage('已生成并复制随机 Webhook 密钥，请点击保存配置使其生效。');
    } catch (_) {
      setMessage('已生成随机 Webhook 密钥，请及时复制并点击保存配置使其生效。');
    }
  });
  document.querySelector('#admin-totp-begin')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    if (!document.querySelector('#admin-totp-enrollment')?.hidden) {
      setTOTPEnrollmentVisible(false, true);
      const currentCodeInput = document.querySelector('#admin-totp-current-code');
      if (currentCodeInput) currentCodeInput.value = '';
      setTOTPMessage('');
      return;
    }
    button.disabled = true;
    button.setAttribute('aria-busy', 'true');
    setTOTPMessage('');
    try {
      const wasEnabled = await refreshTOTPState();
      const currentCodeInput = document.querySelector('#admin-totp-current-code');
      const currentCode = currentCodeInput?.value.trim() || '';
      if (wasEnabled && !currentCode) {
        setTOTPMessage('请输入当前验证器验证码');
        currentCodeInput?.focus();
        return;
      }
      const customSecretInput = document.querySelector('#admin-totp-custom-secret');
      const customSecret = customSecretInput?.value.trim() || '';
      const result = await requestAdminTOTP('begin', { currentCode, secret: customSecret });
      if (customSecretInput) customSecretInput.value = '';
      const qr = document.querySelector('#admin-totp-qr');
      const secret = document.querySelector('#admin-totp-secret');
      if (qr) qr.src = result.qrDataURI;
      if (secret) secret.textContent = result.secret;
      const copyButton = document.querySelector('#admin-totp-copy-secret');
      if (copyButton) copyButton.disabled = !result.secret;
      setTOTPEnrollmentVisible(true);
      document.querySelector('#admin-totp-confirm-code')?.focus();
    } catch (error) {
      setTOTPMessage(error.message);
    } finally {
      button.disabled = false;
      button.removeAttribute('aria-busy');
    }
  });
  document.querySelector('#admin-totp-confirm')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const code = document.querySelector('#admin-totp-confirm-code')?.value.trim() || '';
    if (!/^\d{6}$/.test(code)) {
      setTOTPMessage('请输入 6 位新验证器验证码');
      return;
    }
    button.disabled = true;
    setTOTPMessage('');
    try {
      await requestAdminTOTP('confirm', { code });
      setTOTPEnrollmentVisible(false);
      document.querySelector('#admin-totp-current-code').value = '';
      document.querySelector('#admin-totp-confirm-code').value = '';
      setTOTPState(true);
      setTOTPMessage('双重验证已启用');
      await window.loadAdminConfig?.();
    } catch (error) {
      setTOTPMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  document.querySelector('#admin-totp-cancel')?.addEventListener('click', () => {
    setTOTPEnrollmentVisible(false, true);
    const currentCodeInput = document.querySelector('#admin-totp-current-code');
    if (currentCodeInput) currentCodeInput.value = '';
    const customSecretInput = document.querySelector('#admin-totp-custom-secret');
    if (customSecretInput) customSecretInput.value = '';
    setTOTPMessage('');
  });
  document.querySelector('#admin-totp-copy-secret')?.addEventListener('click', async () => {
    const secret = document.querySelector('#admin-totp-secret');
    if (!secret?.textContent) return;
    try {
      await navigator.clipboard.writeText(secret.textContent);
      setTOTPMessage('双重验证密钥已复制');
    } catch (_) {
      const selection = window.getSelection();
      const range = document.createRange();
      range.selectNodeContents(secret);
      selection?.removeAllRanges();
      selection?.addRange(range);
      setTOTPMessage('复制失败，请手动复制已选中的密钥');
    }
  });
  document.querySelector('#admin-totp-disable')?.addEventListener('click', () => {
    setTOTPDisableVisible(true);
    document.querySelector('#admin-totp-disable-password')?.focus();
  });
  document.querySelector('#admin-totp-disable-cancel')?.addEventListener('click', () => {
    setTOTPDisableVisible(false);
    document.querySelector('#admin-totp-disable-password').value = '';
    document.querySelector('#admin-totp-disable-code').value = '';
  });
  document.querySelector('#admin-totp-disable-confirm')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const password = document.querySelector('#admin-totp-disable-password')?.value || '';
    const code = document.querySelector('#admin-totp-disable-code')?.value.trim() || '';
    if (!password || !/^\d{6}$/.test(code)) {
      setTOTPMessage('请输入管理员密码和 6 位当前验证码');
      return;
    }
    button.disabled = true;
    setTOTPMessage('');
    try {
      await requestAdminTOTP('disable', { password, code });
      setTOTPDisableVisible(false);
      document.querySelector('#admin-totp-disable-password').value = '';
      document.querySelector('#admin-totp-disable-code').value = '';
      setTOTPState(false);
      setTOTPMessage('双重验证已关闭');
      await window.loadAdminConfig?.();
    } catch (error) {
      setTOTPMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  document.querySelector('#admin-totp-current-code')?.addEventListener('keydown', event => {
    if (event.key === 'Enter') {
      event.preventDefault();
      document.querySelector('#admin-totp-begin')?.click();
    }
  });
  document.querySelector('#admin-totp-confirm-code')?.addEventListener('keydown', event => {
    if (event.key === 'Enter') {
      event.preventDefault();
      document.querySelector('#admin-totp-confirm')?.click();
    }
  });
  ['#admin-totp-disable-password', '#admin-totp-disable-code'].forEach(selector => {
    document.querySelector(selector)?.addEventListener('keydown', event => {
      if (event.key === 'Enter') {
        event.preventDefault();
        document.querySelector('#admin-totp-disable-confirm')?.click();
      }
    });
  });
  document.querySelector('#reloadServiceButton')?.addEventListener('click', async event => {
    const ok = await (window.confirmAdminAction
      ? window.confirmAdminAction({
        title: '确认重新加载服务',
        message: '重新加载服务将应用新的端口、入口和监听配置，期间连接会短暂中断。确定继续吗？',
        confirmText: '确认重新加载',
        tone: 'warning'
      })
      : Promise.resolve(window.confirm('重新加载服务将短暂中断连接，确定继续吗？')));
    if (!ok) return;
    const button = event.currentTarget;
    button.disabled = true;
    try {
      const result = await requestServiceControl('reload');
      setMessage(result.message || '重新加载请求已发送。');
    } catch (error) {
      setMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  document.querySelector('#stopServiceButton')?.addEventListener('click', async event => {
    const ok = await (window.confirmAdminAction
      ? window.confirmAdminAction({
        title: '确认停止服务',
        message: '停止服务后，网页管理端、玩家端以及插件监听接口都将立即下线，您需要登录主机手动重新启动。',
        confirmText: '确认停止服务',
        tone: 'danger',
        requireAck: true,
        ackText: '我已了解停止服务后网页将无法访问，确认继续'
      })
      : Promise.resolve(window.confirm('停止服务后网页会暂时无法访问。确定停止吗？')));
    if (!ok) return;
    const button = event.currentTarget;
    button.disabled = true;
    try {
      const result = await requestServiceControl('stop');
      setMessage(result.message || '停止请求已发送。');
    } catch (error) {
      setMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  document.querySelector('#installAutostartButton')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    try {
      const result = await requestServiceControl('install-autostart');
      syncServiceControlButtons(result.serviceControl || { available: true, autostartSupported: true, autostartInstalled: true });
      setMessage(result.message || '已安装当前用户开机自启。');
    } catch (error) {
      setMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  form?.querySelectorAll('.admin-toggle input[type="checkbox"], select[data-key]').forEach(input => {
    input.addEventListener('change', syncFeatureToggles);
  });

  ['#statusAlertWebhookOutageBody', '#statusAlertWebhookRecoveryBody'].forEach(selector => {
    const node = document.querySelector(selector);
    if (!node) return;
    node.addEventListener('focus', () => { lastWebhookFocusedInput = node; });
  });

  document.querySelector('#webhook-fill-template')?.addEventListener('click', fillGenericWebhookTemplates);
  renderWebhookVarsBar();
  syncFeatureToggles();

  document.querySelector('#uninstallAutostartButton')?.addEventListener('click', async event => {
    const ok = await (window.confirmAdminAction
      ? window.confirmAdminAction({
        title: '确认移除开机自启',
        message: '移除当前用户的开机自启后，主机重启时服务将不会自动启动。确定继续吗？',
        confirmText: '确认移除',
        tone: 'danger'
      })
      : Promise.resolve(window.confirm('移除当前用户的开机自启？')));
    if (!ok) return;
    const button = event.currentTarget;
    button.disabled = true;
    try {
      const result = await requestServiceControl('uninstall-autostart');
      syncServiceControlButtons(result.serviceControl || { available: true, autostartSupported: true, autostartInstalled: false });
      setMessage(result.message || '已移除当前用户开机自启。');
    } catch (error) {
      setMessage(error.message);
    } finally {
      button.disabled = false;
    }
  });
  document.querySelector('#addStatusServerButton')?.addEventListener('click', () => addStatusListRow('statusServers'));
  document.querySelector('#addStatusAPIButton')?.addEventListener('click', () => addStatusListRow('statusAPIs'));
  document.querySelector('#addAnnouncementButton')?.addEventListener('click', addAnnouncementItem);

  document.querySelectorAll('[data-mail-scene]').forEach(btn => {
    btn.addEventListener('click', () => {
      readMailEditorIntoState();
      activeMailScene = btn.dataset.mailScene || 'register';
      setMailTemplateStatus('');
      renderMailTemplateEditor();
    });
  });

  document.querySelectorAll('[data-mail-mode]').forEach(btn => {
    btn.addEventListener('click', () => {
      readMailEditorIntoState();
      const mode = btn.dataset.mailMode === 'html' ? 'html' : 'visual';
      const entry = mailTemplatesState[activeMailScene] || { ...mailSceneDefaults[activeMailScene] };
      entry.mode = mode;
      mailTemplatesState[activeMailScene] = entry;
      applyMailEditorModeUI(mode);
      syncMailTemplatesHidden();
      scheduleMailPreview(true);
    });
  });

  [
    '#mail-tpl-subject', '#mail-tpl-brand', '#mail-tpl-color-hex', '#mail-tpl-title',
    '#mail-tpl-intro', '#mail-tpl-highlight-label', '#mail-tpl-highlight-value',
    '#mail-tpl-footer', '#mail-tpl-html'
  ].forEach(selector => {
    const node = document.querySelector(selector);
    if (!node) return;
    node.addEventListener('focus', () => { lastMailFocusedInput = node; });
    node.addEventListener('input', () => {
      readMailEditorIntoState();
      scheduleMailPreview();
    });
  });

  document.querySelector('#mail-tpl-color-picker')?.addEventListener('input', event => {
    const hex = document.querySelector('#mail-tpl-color-hex');
    if (hex) hex.value = event.currentTarget.value;
    readMailEditorIntoState();
    scheduleMailPreview();
  });

  document.querySelector('#mail-tpl-import-visual')?.addEventListener('click', async () => {
    const htmlArea = document.querySelector('#mail-tpl-html');
    if (!htmlArea) return;
    if (!lastVisualSourceHTML) await refreshMailPreview();
    if (lastVisualSourceHTML) {
      htmlArea.value = lastVisualSourceHTML;
      readMailEditorIntoState();
      setMailTemplateStatus('已从当前可视化模板生成 HTML 源码，可直接修改后保存。');
      scheduleMailPreview(true);
    }
  });

  document.querySelector('#mail-tpl-reset')?.addEventListener('click', async () => {
    const ok = await (window.confirmAdminAction
      ? window.confirmAdminAction({
        title: '恢复默认邮件模板',
        message: '确定要将当前场景的邮件模板恢复为默认设置吗？当前未保存的可视化修改与自定义 HTML 源码将被清空。',
        confirmText: '确认恢复默认',
        tone: 'warning'
      })
      : Promise.resolve(window.confirm('确定要恢复当前场景的默认邮件模板吗？')));
    if (!ok) return;
    mailTemplatesState[activeMailScene] = { ...mailSceneDefaults[activeMailScene] };
    renderMailTemplateEditor();
    setMailTemplateStatus('已恢复当前场景默认模板（点击“保存配置”生效）。');
  });

  document.querySelectorAll('[data-mail-vp]').forEach(btn => {
    btn.addEventListener('click', () => {
      const mobile = btn.dataset.mailVp === 'mobile';
      document.querySelector('#mail-preview-stage')?.classList.toggle('is-mobile', mobile);
      document.querySelectorAll('[data-mail-vp]').forEach(item => {
        const active = item === btn;
        item.classList.toggle('active', active);
        item.setAttribute('aria-pressed', String(active));
      });
    });
  });

  document.addEventListener('gbcserver:languagechange', () => {
    if (Array.isArray(lastPluginListenerItems)) {
      window.renderPluginListenerStatuses?.(lastPluginListenerContainer, lastPluginListenerItems);
    }
    if (latestUpdateInfo) {
      renderUpdateStatus(latestUpdateInfo);
    }
    renderMailVarsBar(activeMailScene);
    renderWebhookVarsBar();
  });

  document.querySelector('#webhook-test-send')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const eventType = document.querySelector('#webhook-test-event')?.value || 'outage';
    const url = document.querySelector('#statusAlertWebhookURL')?.value.trim() || '';
    const method = document.querySelector('#statusAlertWebhookMethod')?.value || 'POST';
    const headers = document.querySelector('#statusAlertWebhookHeaders')?.value || '';
    const secret = document.querySelector('#statusAlertWebhookSecret')?.value.trim() || '';
    const outageBody = document.querySelector('#statusAlertWebhookOutageBody')?.value || '';
    const recoveryBody = document.querySelector('#statusAlertWebhookRecoveryBody')?.value || '';
    button.disabled = true;
    setWebhookTestStatus('正在发送测试 Webhook...');
    try {
      const response = await fetch('/api/admin/alert/webhook/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
        body: JSON.stringify({
          event: eventType,
          url,
          method,
          headers,
          secret,
          outageBody,
          recoveryBody
        })
      });
      const result = await responseJSON(response, '测试 Webhook 发送失败');
      setWebhookTestStatus(result.message || '测试 Webhook 已发送。');
    } catch (error) {
      setWebhookTestStatus(error.message || '测试 Webhook 发送失败');
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#mail-test-send')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const to = document.querySelector('#mail-test-to')?.value.trim() || '';
    if (!to) {
      setMailTemplateStatus('请先输入测试收件邮箱地址。');
      document.querySelector('#mail-test-to')?.focus();
      return;
    }
    readMailEditorIntoState();
    button.disabled = true;
    setMailTemplateStatus('正在发送测试邮件...');
    try {
      const response = await fetch('/api/admin/mail/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
        body: JSON.stringify({
          to,
          scene: activeMailScene,
          template: mailTemplatesState[activeMailScene]
        })
      });
      const result = await responseJSON(response, '测试邮件发送失败');
      setMailTemplateStatus(result.message || '测试邮件已发送。');
    } catch (error) {
      setMailTemplateStatus(error.message || '测试邮件发送失败');
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#admin-setup-form')?.addEventListener('submit', async event => {
    event.preventDefault();
    const button = event.currentTarget.querySelector('[type="submit"]');
      const notice = document.querySelector('#admin-auth-status');
    button.disabled = true;
    if (notice) notice.textContent = '';
    try {
      await responseJSON(await fetch('/api/admin/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          username: document.querySelector('#setup-username').value,
          password: document.querySelector('#setup-password').value
        })
      }), '管理员初始化失败');
      document.querySelector('#admin-setup-panel').style.display = 'none';
      document.querySelector('#login-page .login-card').style.display = '';
      document.querySelector('#login-username').value = document.querySelector('#setup-username').value;
      if (notice) notice.textContent = '初始化完成，请登录。';
      const loginStatus = document.querySelector('#admin-login-status');
      if (loginStatus) loginStatus.textContent = '初始化完成，请登录。';
    } catch (error) {
      if (notice) notice.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });

  async function requestSecurityLockouts(payload = { action: 'list' }) {
    const response = await fetch('/api/admin/security/lockouts', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Admin-Session': currentSession() },
      body: JSON.stringify(payload)
    });
    return responseJSON(response, '读取锁定状态失败');
  }

  function renderSecurityLockouts(lockouts) {
    const statusEl = document.querySelector('#securityLockoutStatus');
    const listEl = document.querySelector('#securityLockoutList');
    if (!listEl) return;
    listEl.textContent = '';
    const items = Array.isArray(lockouts) ? lockouts : [];
    if (statusEl) {
      statusEl.textContent = items.length > 0
        ? `当前共有 ${items.length} 条生效中的防爆破锁定记录。`
        : '当前无生效中的防爆破锁定记录。';
    }
    items.forEach(item => {
      const row = document.createElement('div');
      row.className = 'security-lockout-item';

      const meta = document.createElement('div');
      meta.className = 'security-lockout-meta';

      const badge = document.createElement('span');
      badge.className = 'admin-badge';
      badge.textContent = item.scope === 'admin' ? '管理员' : '玩家';
      meta.appendChild(badge);

      const keyCode = document.createElement('code');
      keyCode.textContent = String(item.key || '');
      meta.appendChild(keyCode);

      const info = document.createElement('span');
      info.className = 'admin-muted';
      info.textContent = `错误 ${item.count || 0} 次 · 剩余 ${item.remainingSeconds || 0} 秒`;
      meta.appendChild(info);

      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'admin-button secondary';
      btn.textContent = '解锁';
      btn.addEventListener('click', async () => {
        btn.disabled = true;
        try {
          const result = await requestSecurityLockouts({ action: 'unlock', scope: item.scope, key: item.key });
          renderSecurityLockouts(result.lockouts);
        } catch (error) {
          if (statusEl) statusEl.textContent = error.message || '解锁失败';
        } finally {
          btn.disabled = false;
        }
      });

      row.appendChild(meta);
      row.appendChild(btn);
      listEl.appendChild(row);
    });
  }

  async function loadSecurityLockouts() {
    const statusEl = document.querySelector('#securityLockoutStatus');
    try {
      const result = await requestSecurityLockouts({ action: 'list' });
      renderSecurityLockouts(result.lockouts);
    } catch (error) {
      if (statusEl) statusEl.textContent = error.message || '读取锁定状态失败';
    }
  }

  document.querySelector('#refreshSecurityLockoutsButton')?.addEventListener('click', () => {
    loadSecurityLockouts();
  });

  document.querySelector('#unlockAllSecurityLockoutsButton')?.addEventListener('click', async event => {
    const btn = event.currentTarget;
    const statusEl = document.querySelector('#securityLockoutStatus');
    btn.disabled = true;
    try {
      const result = await requestSecurityLockouts({ action: 'unlock', scope: 'all' });
      renderSecurityLockouts(result.lockouts);
      if (statusEl) statusEl.textContent = `已解锁 ${result.unlocked || 0} 条锁定记录。`;
    } catch (error) {
      if (statusEl) statusEl.textContent = error.message || '全部解锁失败';
    } finally {
      btn.disabled = false;
    }
  });

  window.addEventListener('load', async () => {
    const loginCard = document.querySelector('#login-page .login-card');
    const setupPanel = document.querySelector('#admin-setup-panel');
    if (loginCard) loginCard.style.display = 'none';
    if (setupPanel) setupPanel.style.display = 'none';
    try {
      const result = await responseJSON(await fetch('/api/admin/status', { method: 'POST', cache: 'no-store' }), '无法读取管理员状态');
      if (result.initialized) {
        if (loginCard) loginCard.style.display = '';
        if (status) status.textContent = '管理员已初始化，请登录。';
      } else if (setupPanel) {
        setupPanel.style.display = 'block';
        if (status) status.textContent = '首次运行，请初始化管理员账户。';
      }
    } catch (error) {
      if (loginCard) loginCard.style.display = '';
      if (status) status.textContent = error.message;
    }
  });
})();
