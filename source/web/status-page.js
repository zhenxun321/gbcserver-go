(() => {
  'use strict';

  const board = document.querySelector('#statusBoard');
  const globalStatus = document.querySelector('#globalStatus');
  const updatedAt = document.querySelector('#updatedAt');
  const MIN_POLL_DELAY_MS = 1000;
  const MIN_FALLBACK_POLL_MS = 5000;
  const MAX_POLL_DELAY_MS = 60000;
  const DEFAULT_POLL_DELAY_MS = 15000;

  let nextSampleAt = 0;
  let samplingIntervalMs = DEFAULT_POLL_DELAY_MS;
  let lastCheckedAt = 0;
  let isRefreshing = false;
  let refreshTimerId = 0;

  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = String(text);
    return node;
  }

  function formatTime(value) {
    const date = new Date(Number(value));
    const locale = window.GBCI18N?.locale?.() || 'zh-CN';
    return Number.isNaN(date.getTime()) ? '--' : date.toLocaleString(locale, { hour12: false });
  }

  function formatAddress(host, port) {
    const address = String(host || '');
    const wrapped = address.includes(':') && !address.startsWith('[') ? `[${address}]` : address;
    return `${wrapped}:${port || ''}`;
  }

  function formatDisplayAddress(server) {
    if (String(server.recordType || '').toLowerCase() === 'srv') {
      return String(server.host || server.address || '').replace(/:\d+$/, '');
    }
    return formatAddress(server.host, server.port);
  }

  function renderHistory(samples = []) {
    const wrapper = element('div', 'status-history-wrap');
    const timeline = element('div', 'status-history');
    const recent = Array.isArray(samples) ? samples.slice(-60) : [];
    const onlineCount = recent.filter(sample => sample.online).length;
    timeline.setAttribute('role', 'img');
    timeline.setAttribute('aria-label', `最近 ${recent.length} 次检测中 ${onlineCount} 次在线`);

    const missing = Math.max(0, 60 - recent.length);
    for (let index = 0; index < 60; index += 1) {
      const sample = index < missing ? null : recent[index - missing];
      const bar = element('span', `status-history-bar ${sample ? (sample.online ? 'is-online' : 'is-offline') : 'is-unknown'}`);
      bar.setAttribute('aria-hidden', 'true');
      if (sample) bar.title = `${sample.online ? '在线' : '离线'} ${formatTime(sample.checkedAt)}`;
      else bar.title = '尚无记录';
      timeline.appendChild(bar);
    }
    const scale = element('div', 'status-history-scale');
    scale.append(element('span', '', '过去'), element('span', '', '现在'));
    wrapper.append(timeline, scale);
    return wrapper;
  }

  function formatCheckSource(source) {
    const raw = String(source || '').trim();
    if (!raw) return '状态探测';
    const lowered = raw.toLowerCase();
    if (lowered === 'direct') return 'TCP 直连';
    if (lowered === 'none') return '全部探测均失败';
    return raw;
  }

  function renderDiagnostics(server) {
    const details = element('details', 'status-details');
    details.appendChild(element('summary', '', '检测详情'));
    const rows = element('dl', 'status-diagnostics');
    const players = server.players || {};
    const latency = Number(server.latencyMs);
    const values = [
      ['检测来源', formatCheckSource(server.source)],
      ['响应时间', Number.isFinite(latency) ? `${Math.round(latency)} ms` : '--'],
      ['版本', server.version || '未知'],
      ['玩家', `${Number(players.online) || 0} / ${Number(players.max) || 0}`],
      ['描述', server.motd || '--']
    ];
    if (server.serverId) {
      values.unshift(['所属子服', String(server.serverId)]);
    }
    if (String(server.recordType || '').toLowerCase() === 'srv') {
      const resolvedTarget = server.resolvedHost
        ? String(server.resolvedHost)
        : '--';
      values.splice(
        1,
        0,
        ['记录类型', 'SRV'],
        ['解析目标', server.resolvedViaSRV ? resolvedTarget : `${resolvedTarget} (回退)`]
      );
    }
    values.forEach(([label, value]) => {
      rows.append(element('dt', '', label), element('dd', '', value));
    });
    details.appendChild(rows);
    return details;
  }

  function renderServer(server) {
    const online = Boolean(server.online);
    const item = element('article', `server-item ${online ? 'is-online' : 'is-offline'}`);
    const heading = element('div', 'server-heading');
    const identity = element('div', 'server-identity');
    identity.append(
      element('h2', 'server-name', server.name || '未命名线路'),
      element('p', 'server-address', formatDisplayAddress(server))
    );
    heading.append(identity, element('span', `status-indicator ${online ? 'online' : 'offline'}`, online ? '在线' : '离线'));

    const availability = element('div', 'availability');
    const count = Number(server.sampleCount7d) || 0;
    const percent = Number(server.availabilityPercent);
    availability.append(
      element('span', 'availability-label', count ? '近 7 天可用率' : '等待历史采样'),
      element('strong', 'availability-value', count ? `${percent.toFixed(2)}%` : '--')
    );

    const history = renderHistory(server.samples);
    const historyCaption = element('div', 'history-caption');
    historyCaption.append(
      element('span', '', '近 60 次记录'),
      element('time', 'status-next-sample', '--')
    );

    item.append(heading, availability, historyCaption, history, renderDiagnostics(server));
    return item;
  }

  function setMessage(message, isError = false) {
    board.replaceChildren(element('p', `status-message${isError ? ' is-error' : ''}`, message));
  }

  let lastFetchAt = 0;

  function clampFallbackInterval(ms) {
    const parsed = Number(ms);
    if (!Number.isFinite(parsed) || parsed <= 0) {
      return DEFAULT_POLL_DELAY_MS;
    }
    return Math.min(MAX_POLL_DELAY_MS, Math.max(MIN_FALLBACK_POLL_MS, Math.round(parsed)));
  }

  function computeNextPollDelay() {
    const now = Date.now();
    if (nextSampleAt > now) {
      return Math.min(MAX_POLL_DELAY_MS, Math.max(MIN_POLL_DELAY_MS, nextSampleAt - now + 500));
    }
    if (nextSampleAt > 0) {
      return MIN_FALLBACK_POLL_MS;
    }
    return clampFallbackInterval(samplingIntervalMs);
  }

  function scheduleNextRefresh() {
    if (refreshTimerId) {
      window.clearTimeout(refreshTimerId);
      refreshTimerId = 0;
    }
    const delay = computeNextPollDelay();
    refreshTimerId = window.setTimeout(() => {
      refreshTimerId = 0;
      if (!document.hidden) {
        updateStatus();
      } else {
        scheduleNextRefresh();
      }
    }, delay);
  }

  async function updateStatus() {
    if (isRefreshing) return;
    if (refreshTimerId) {
      window.clearTimeout(refreshTimerId);
      refreshTimerId = 0;
    }
    isRefreshing = true;
    lastFetchAt = Date.now();
    const refreshButton = document.querySelector('#refreshStatus');
    refreshButton?.classList.add('is-refreshing');
    try {
      const response = await fetch('/api/serverStatus', { method: 'POST', cache: 'no-store' });
      const data = await response.json();
      if (!response.ok || !data.success || !Array.isArray(data.servers)) {
        throw new Error(data.message || '状态接口暂不可用');
      }
      if (Number.isFinite(Number(data.samplingIntervalMs)) && Number(data.samplingIntervalMs) > 0) {
        samplingIntervalMs = Number(data.samplingIntervalMs);
      }
      board.replaceChildren();
      if (data.disabled || data.enabled === false) {
        setMessage('管理员未启用服务器在线检测');
        globalStatus.className = 'global-status is-neutral';
        globalStatus.lastElementChild.textContent = '检测未启用';
        lastCheckedAt = 0;
        updatedAt.textContent = '--';
        nextSampleAt = 0;
        updateCountdown();
        return;
      }
      if (data.servers.length === 0) {
        setMessage('尚未配置状态线路');
        globalStatus.className = 'global-status is-neutral';
        globalStatus.lastElementChild.textContent = '等待线路配置';
      } else {
        const offlineCount = data.servers.filter(server => !server.online).length;
        globalStatus.className = `global-status ${offlineCount ? 'is-warning' : 'is-healthy'}`;
        globalStatus.lastElementChild.textContent = offlineCount
          ? `${offlineCount} 条线路离线`
          : '所有线路正常';
        const distinctServerIds = new Set(data.servers.map(s => String(s.serverId || '').trim()).filter(Boolean));
        if (distinctServerIds.size > 1) {
          const groups = new Map();
          data.servers.forEach(server => {
            const key = String(server.serverId || '').trim() || '__ungrouped__';
            if (!groups.has(key)) groups.set(key, []);
            groups.get(key).push(server);
          });
          groups.forEach((items, key) => {
            const section = element('section', 'server-group');
            const displayName = items.map(s => String(s.serverName || '').trim()).find(Boolean);
            const groupLabel = key === '__ungrouped__'
              ? '通用线路'
              : (displayName ? `${displayName} (${key})` : `子服节点：${key}`);
            section.appendChild(element('h3', 'server-group-title', groupLabel));
            items.forEach(server => section.appendChild(renderServer(server)));
            board.appendChild(section);
          });
        } else {
          data.servers.forEach(server => board.appendChild(renderServer(server)));
        }
      }
      const versionNode = document.getElementById('statusSystemVersion');
      if (versionNode && data.appVersion) {
        const ver = String(data.appVersion).trim();
        versionNode.textContent = ver.startsWith('v') || ver.startsWith('V') ? ver : `v${ver}`;
      }
      lastCheckedAt = Math.max(0, ...data.servers.map(server => Number(server.checkedAt) || 0));
      updatedAt.textContent = lastCheckedAt ? formatTime(lastCheckedAt) : '--';
      nextSampleAt = Number(data.nextSampleAt) || 0;
      updateCountdown();
    } catch (error) {
      setMessage(error.message || '读取线路状态失败', true);
      globalStatus.className = 'global-status is-warning';
      globalStatus.lastElementChild.textContent = '状态读取失败';
    } finally {
      isRefreshing = false;
      refreshButton?.classList.remove('is-refreshing');
      scheduleNextRefresh();
    }
  }

  function updateCountdown() {
    if (!nextSampleAt) {
      document.querySelectorAll('.status-next-sample').forEach(node => { node.textContent = '--'; });
      return;
    }
    const remaining = Math.max(0, Math.ceil((nextSampleAt - Date.now()) / 1000));
    const minutes = Math.floor(remaining / 60);
    const seconds = String(remaining % 60).padStart(2, '0');
    const label = remaining === 0
      ? '即将采样'
      : minutes > 0 ? `${minutes} 分 ${seconds} 秒后刷新` : `${remaining} 秒后刷新`;
    document.querySelectorAll('.status-next-sample').forEach(node => { node.textContent = label; });
  }

  document.querySelector('#refreshStatus')?.addEventListener('click', updateStatus);
  document.addEventListener('gbcserver:languagechange', () => {
    if (lastCheckedAt) updatedAt.textContent = formatTime(lastCheckedAt);
    updateCountdown();
  });
  window.setInterval(() => {
    if (!document.hidden) updateCountdown();
  }, 1000);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      updateCountdown();
      if (Date.now() - lastFetchAt >= MIN_FALLBACK_POLL_MS) {
        updateStatus();
      } else {
        scheduleNextRefresh();
      }
    }
  });
  updateStatus();
})();
