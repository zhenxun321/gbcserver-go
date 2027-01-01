(() => {
  const sessionKey = 'adminSession';
  const serverSelect = document.querySelector('#plugin-token-server-id');
  const transportSelect = document.querySelector('#plugin-token-transport');
  const apiHostField = document.querySelector('#plugin-api-host-field');
  const scope = document.querySelector('#plugin-token-scope');
  const apiHost = document.querySelector('#plugin-api-host');
  const expiresAt = document.querySelector('#plugin-token-expiry');
  const status = document.querySelector('#plugin-token-status');
  const list = document.querySelector('#plugin-token-list');
  const issuedPanel = document.querySelector('#issued-plugin-token');
  const snippet = document.querySelector('#plugin-config-snippet');

  const nodeServerIdInput = document.querySelector('#node-server-id');
  const nodeNameInput = document.querySelector('#node-name');
  const nodeDescInput = document.querySelector('#node-description');
  const nodeCIDRsInput = document.querySelector('#node-allowed-cidrs');
  const nodeStatusEl = document.querySelector('#server-node-status');
  const nodeListEl = document.querySelector('#server-nodes-list');

  const apiKeysPanel = document.querySelector('#admin-api-keys-panel');
  const apiKeyNameInput = document.querySelector('#admin-api-key-name');
  const apiKeyCIDRsInput = document.querySelector('#admin-api-key-cidrs');
  const apiKeyExpiryInput = document.querySelector('#admin-api-key-expiry');
  const apiKeyStatusEl = document.querySelector('#admin-api-key-status');
  const apiKeyGlobalStatusEl = document.querySelector('#admin-api-key-global-status');
  const apiKeyListEl = document.querySelector('#admin-api-key-list');
  const apiKeyIssuedPanel = document.querySelector('#issued-admin-api-key');
  const apiKeySnippetEl = document.querySelector('#admin-api-key-snippet');
  let lastIssuedAdminAPIKey = '';

  let tokenData = null;
  let serverNodes = [];
  let defaultServerId = 'default';
  let apiHostChanged = false;

  function setStatus(message, isError = false) {
    if (!status) return;
    status.textContent = message || '';
    status.classList.toggle('error', isError);
  }

  function setNodeStatus(message, isError = false) {
    if (!nodeStatusEl) return;
    nodeStatusEl.textContent = message || '';
    nodeStatusEl.classList.toggle('error', isError);
  }

  function setAPIKeyStatus(message, isError = false) {
    if (!apiKeyStatusEl) return;
    apiKeyStatusEl.textContent = message || '';
    apiKeyStatusEl.classList.toggle('error', isError);
  }

  function formatAPIKeyTime(ms) {
    if (!ms || Number(ms) <= 0) return '未使用';
    try {
      return new Date(Number(ms)).toLocaleString();
    } catch (_) {
      return String(ms);
    }
  }

  function renderAdminAPIKeys(items) {
    if (!apiKeyListEl) return;
    apiKeyListEl.textContent = '';
    if (!items || !items.length) {
      const empty = document.createElement('p');
      empty.className = 'plugin-token-empty';
      empty.textContent = '暂无已签发的第三方管理员 API 密钥。';
      apiKeyListEl.append(empty);
      return;
    }
    const now = Date.now();
    const t = s => window.GBCI18N?.t ? window.GBCI18N.t(s) : s;
    for (const item of items) {
      const row = document.createElement('div');
      row.className = 'plugin-token-row admin-api-key-row';

      const info = document.createElement('span');
      const isRevoked = Boolean(item.revokedAt);
      const isExpired = Boolean(item.expiresAt) && Number(item.expiresAt) <= now;
      const stateLabel = isRevoked ? t('已撤销') : isExpired ? t('已过期') : t('有效');
      const scopesText = Array.isArray(item.scopes) && item.scopes.length ? item.scopes.join(', ') : '-';
      const cidrText = item.allowedCidrs ? `CIDR: ${item.allowedCidrs}` : t('CIDR: 不限');
      const usedLabel = t('最近使用');
      const expLabel = t('到期');
      const permLabel = t('权限');
      const usedText = item.lastUsedAt
        ? usedLabel + ': ' + formatAPIKeyTime(item.lastUsedAt) + (item.lastUsedIp ? ' (' + item.lastUsedIp + ')' : '')
        : t('尚未调用');
      const expText = item.expiresAt ? expLabel + ': ' + formatAPIKeyTime(item.expiresAt) : t('长期有效');
      info.textContent = (item.name || item.keyId) + ' [' + (item.keyPrefix || item.keyId) + '...] · ' + stateLabel + ' · ' + permLabel + ': ' + scopesText + ' · ' + cidrText + ' · ' + expText + ' · ' + usedText;
      row.append(info);

      if (!isRevoked) {
        const revoke = document.createElement('button');
        revoke.type = 'button';
        revoke.className = 'admin-button danger';
        revoke.textContent = '撤销';
        revoke.addEventListener('click', async () => {
          revoke.disabled = true;
          setAPIKeyStatus('');
          try {
            await request('/api/admin/api-keys', 'POST', { action: 'revoke', keyId: item.keyId });
            await loadAdminAPIKeys();
            setAPIKeyStatus('管理员 API 密钥已撤销。');
          } catch (error) {
            revoke.disabled = false;
            setAPIKeyStatus(error.message, true);
          }
        });
        row.append(revoke);
      }
      apiKeyListEl.append(row);
    }
  }

  async function loadAdminAPIKeys() {
    if (!apiKeyListEl) return;
    try {
      const data = await request('/api/admin/api-keys', 'POST', { action: 'list' });
      const enabled = Boolean(data.enabled);
      if (apiKeysPanel) {
        apiKeysPanel.hidden = !enabled;
      }
      if (!enabled && apiKeyIssuedPanel) {
        apiKeyIssuedPanel.hidden = true;
      }
      if (apiKeyGlobalStatusEl) {
        const t = s => window.GBCI18N?.t ? window.GBCI18N.t(s) : s;
        const switchText = enabled ? t('已开启') : t('已关闭（需在运行配置中开启）');
        const httpsText = data.requireHttps === false ? t('允许 HTTP') : t('非本机强制 HTTPS');
        const globalLabel = t('全局状态');
        const transportLabel = t('传输要求');
        apiKeyGlobalStatusEl.textContent = globalLabel + ': ' + switchText + ' · ' + transportLabel + ': ' + httpsText;
      }
      if (enabled) {
        renderAdminAPIKeys(data.keys || []);
      } else {
        apiKeyListEl.textContent = '';
      }
    } catch (error) {
      setAPIKeyStatus(error.message, true);
    }
  }


  async function request(path, method = 'POST', body) {
    const options = {
      method,
      cache: 'no-store',
      headers: { 'X-Admin-Session': localStorage.getItem(sessionKey) || '' }
    };
    if (body !== undefined) {
      options.headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(body);
    }
    const response = await fetch(path, options);
    const data = await response.json().catch(() => ({}));
    if (!response.ok || data.success === false) {
      const error = new Error(data.message || '操作失败');
      error.status = response.status;
      throw error;
    }
    return data;
  }

  function defaultURL() {
    if (!tokenData) return '';
    return scope?.value === 'coupon.redeem' ? tokenData.couponURL : tokenData.whitelistURL;
  }

  function defaultHost() {
    const value = defaultURL();
    if (!value) return '';
    try {
      return new URL(value).hostname.replace(/^\[|\]$/g, '');
    } catch (_) {
      return '';
    }
  }

  function syncTransportUI() {
    if (!transportSelect || !apiHostField) return;
    const isPublic = transportSelect.value === 'public';
    apiHostField.style.display = isPublic ? 'none' : '';
  }

  function syncServerSelectors() {
    if (serverSelect) {
      const prev = serverSelect.value;
      serverSelect.textContent = '';
      const items = serverNodes.length ? serverNodes : [{ serverId: defaultServerId || 'default', name: defaultServerId || 'default', enabled: true }];
      for (const node of items) {
        const option = document.createElement('option');
        option.value = node.serverId;
        const suffix = node.enabled === false ? '（已停用）' : node.isDefault ? '（默认）' : '';
        option.textContent = `${node.name || node.serverId} [${node.serverId}]${suffix}`;
        serverSelect.appendChild(option);
      }
      if (items.some(item => item.serverId === prev)) {
        serverSelect.value = prev;
      } else if (items.some(item => item.serverId === defaultServerId)) {
        serverSelect.value = defaultServerId;
      }
    }
    window.dispatchEvent(new CustomEvent('gbcserver:serversupdated', {
      detail: { servers: serverNodes.slice(), defaultServerId }
    }));
  }

  function renderServerNodes(nodes) {
    if (!nodeListEl) return;
    nodeListEl.textContent = '';
    if (!nodes.length) {
      const empty = document.createElement('p');
      empty.className = 'plugin-token-empty';
      empty.textContent = '暂无服务器节点。';
      nodeListEl.append(empty);
      return;
    }

    for (const node of nodes) {
      const row = document.createElement('div');
      row.className = 'plugin-token-row server-node-row';

      const identity = document.createElement('span');
      const flags = [];
      if (node.isDefault) flags.push('默认');
      if (!node.enabled) flags.push('已停用');
      const flagText = flags.length ? ` [${flags.join(' / ')}]` : '';
      identity.textContent = `${node.name || node.serverId} (${node.serverId})${flagText}`;

      const live = document.createElement('span');
      const tr = (text) => window.GBCI18N?.t(text) || text;
      const rt = node.node || node.runtime || {};
      const isOnline = Boolean(rt.ready ?? rt.online);
      if (isOnline) {
        const mcVersion = rt.serverVersion || rt.mcVersion || '';
        const ver = [mcVersion, rt.pluginVersion ? `GBC ${rt.pluginVersion}` : ''].filter(Boolean).join(' · ');
        const liveParts = [tr(`在线 · ${rt.onlinePlayers ?? 0} 人`)];
        if (ver) liveParts.push(ver);
        if (node.pluginUpdateAvailable && node.targetPluginVersion) {
          liveParts.push(tr(`⚠ 插件可升级至 v${node.targetPluginVersion}`));
        }
        const remoteIp = rt.lastRemoteIp || rt.remoteIp || '';
        if (remoteIp) liveParts.push(remoteIp);
        if (rt.multiIpConflict ?? rt.ipConflict) liveParts.push(tr('⚠多IP冲突'));
        live.textContent = liveParts.join(' · ');
      } else {
        const lastSeenAt = rt.lastHeartbeatAt || rt.lastHandshakeAt || rt.lastSeenAt || 0;
        live.textContent = lastSeenAt ? `离线（上次活跃 ${new Date(lastSeenAt).toLocaleString()}）` : '离线（未握手）';
      }

      const meta = document.createElement('span');
      const cidrText = node.allowedCidrs ? `CIDR: ${node.allowedCidrs}` : tr('CIDR: 跟随全局');
      const catalogText = tr(node.hasItemCatalog ? '已同步物品库' : '回退默认物品库');
      const tokenCount = node.tokenCount ?? node.activeTokens ?? 0;
      meta.textContent = [tr(`有效令牌 ${tokenCount}`), catalogText, cidrText].join(' · ');

      const actions = document.createElement('div');
      actions.className = 'server-node-actions';

      if (!node.isDefault && node.enabled) {
        const setDefBtn = document.createElement('button');
        setDefBtn.className = 'admin-button secondary';
        setDefBtn.type = 'button';
        setDefBtn.textContent = '设为默认';
        setDefBtn.addEventListener('click', async () => {
          setDefBtn.disabled = true;
          try {
            await request(`/api/admin/servers/${encodeURIComponent(node.serverId)}`, 'POST', { action: 'update', setDefault: true });
            await loadServerNodes();
            setNodeStatus(`已将 ${node.serverId} 设为默认服务器节点。`);
          } catch (error) {
            setNodeStatus(error.message, true);
          } finally {
            setDefBtn.disabled = false;
          }
        });
        actions.append(setDefBtn);
      }

      const toggleBtn = document.createElement('button');
      toggleBtn.className = 'admin-button secondary';
      toggleBtn.type = 'button';
      toggleBtn.textContent = node.enabled ? '停用' : '启用';
      toggleBtn.addEventListener('click', async () => {
        toggleBtn.disabled = true;
        try {
          await request(`/api/admin/servers/${encodeURIComponent(node.serverId)}`, 'POST', { action: 'update', enabled: !node.enabled });
          await loadServerNodes();
          setNodeStatus(node.enabled ? `节点 ${node.serverId} 已停用。` : `节点 ${node.serverId} 已启用。`);
        } catch (error) {
          setNodeStatus(error.message, true);
        } finally {
          toggleBtn.disabled = false;
        }
      });
      actions.append(toggleBtn);

      const snippetBtn = document.createElement('button');
      snippetBtn.className = 'admin-button secondary';
      snippetBtn.type = 'button';
      snippetBtn.textContent = '配置片段';
      snippetBtn.addEventListener('click', async () => {
        snippetBtn.disabled = true;
        try {
          const transport = transportSelect?.value === 'public' ? 'public' : 'lan';
          const result = await request('/api/admin/servers', 'POST', {
            action: 'configSnippet',
            serverId: node.serverId,
            transport,
            apiHost: apiHost?.value.trim() || ''
          });
          if (snippet && issuedPanel) {
            snippet.textContent = result.snippet || '';
            issuedPanel.hidden = false;
          }
          setNodeStatus(transport === 'public'
            ? `已生成节点 ${node.serverId} 的公网 HTTPS GBCPlugin 配置片段。`
            : `已生成节点 ${node.serverId} 的内网 GBCPlugin 配置片段。`);
        } catch (error) {
          setNodeStatus(error.message, true);
        } finally {
          snippetBtn.disabled = false;
        }
      });
      actions.append(snippetBtn);

      if (nodes.length > 1) {
        const delBtn = document.createElement('button');
        delBtn.className = 'admin-button danger';
        delBtn.type = 'button';
        delBtn.textContent = '删除';
        delBtn.addEventListener('click', async () => {
          const ok = await (window.confirmAdminAction
            ? window.confirmAdminAction({
              title: '确认删除服务器节点',
              message: `确定要删除服务器节点 ${node.name || node.serverId} (${node.serverId}) 吗？`,
              confirmText: '确认删除',
              tone: 'danger'
            })
            : Promise.resolve(window.confirm(`确定删除节点 ${node.serverId}？`)));
          if (!ok) return;
          delBtn.disabled = true;
          try {
            await request(`/api/admin/servers/${encodeURIComponent(node.serverId)}`, 'POST', { action: 'delete' });
            await loadServerNodes();
            setNodeStatus(`节点 ${node.serverId} 已删除。`);
          } catch (error) {
            delBtn.disabled = false;
            setNodeStatus(error.message, true);
          }
        });
        actions.append(delBtn);
      }

      row.append(identity, live, meta, actions);
      nodeListEl.append(row);
    }
  }

  async function loadServerNodes() {
    if (!localStorage.getItem(sessionKey)) return [];
    try {
      const data = await request('/api/admin/servers', 'POST', { action: 'list' });
      serverNodes = Array.isArray(data.servers) ? data.servers : [];
      defaultServerId = data.defaultServerId || defaultServerId || 'default';
      renderServerNodes(serverNodes);
      syncServerSelectors();
      setNodeStatus('');
      return serverNodes;
    } catch (error) {
      setNodeStatus(error.message, true);
      if (error.status === 401) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
      return [];
    }
  }

  function renderTokens(items) {
    if (!list) return;
    list.textContent = '';
    if (!items.length) {
      const empty = document.createElement('p');
      empty.className = 'plugin-token-empty';
      empty.textContent = '还没有签发令牌。';
      list.append(empty);
      return;
    }
    for (const item of items) {
      const row = document.createElement('div');
      row.className = 'plugin-token-row';

      const identity = document.createElement('span');
      identity.textContent = `${item.token_id}  [${item.server_id}]`;
      const permission = document.createElement('span');
      permission.textContent = item.scope === 'all' ? '统一插件' : item.scope === 'whitelist' ? '白名单' : '兑换码';
      const state = document.createElement('span');
      const expired = item.expires_at && item.expires_at <= Date.now();
      state.textContent = item.revoked_at ? '已撤销' : expired ? '已过期' : '有效';
      const created = document.createElement('span');
      const createdDate = new Date(item.created_at);
      const expiresDate = item.expires_at ? new Date(item.expires_at) : null;
      const createdText = Number.isNaN(createdDate.getTime()) ? '' : createdDate.toLocaleString();
      const expiresText = !expiresDate ? '长期有效' : Number.isNaN(expiresDate.getTime()) ? '' : expiresDate.toLocaleString();
      created.textContent = `签发 ${createdText}，过期 ${expiresText}`;
      row.append(identity, permission, state, created);

      if (!item.revoked_at && !expired) {
        const revoke = document.createElement('button');
        revoke.className = 'admin-button danger';
        revoke.type = 'button';
        revoke.textContent = '撤销';
        revoke.addEventListener('click', async () => {
          const ok = await (window.confirmAdminAction
            ? window.confirmAdminAction({
              title: '确认撤销插件令牌',
              message: `确定要撤销令牌 ${item.token_id}（节点 ${item.server_id}）吗？使用该令牌的游戏服插件将立即失去访问权限。`,
              confirmText: '确认撤销',
              tone: 'danger'
            })
            : Promise.resolve(window.confirm(`撤销令牌 ${item.token_id}？`)));
          if (!ok) return;
          revoke.disabled = true;
          try {
            await request(`/api/admin/plugin-tokens/${encodeURIComponent(item.token_id)}`, 'POST');
            await loadTokens();
            setStatus('令牌已撤销。');
          } catch (error) {
            revoke.disabled = false;
            setStatus(error.message, true);
          }
        });
        row.append(revoke);
      }
      list.append(row);
    }
  }

  async function loadTokens() {
    try {
      const [data] = await Promise.all([
        request('/api/admin/plugin-tokens', 'POST', { action: 'list' }),
        loadServerNodes(),
        loadAdminAPIKeys()
      ]);
      tokenData = data;
      const serverIdLabel = document.querySelector('#plugin-server-id');
      if (serverIdLabel) serverIdLabel.textContent = tokenData.serverID || defaultServerId;
      window.renderPluginListenerStatuses?.(document.querySelector('#plugin-listener-status'), tokenData.pluginListeners);
      if (transportSelect) {
        const publicOpt = transportSelect.querySelector('option[value="public"]');
        if (publicOpt) {
          publicOpt.textContent = tokenData.publicPluginEnabled
            ? `跨公网统一入口（${tokenData.publicPluginURL || 'Public HTTPS'}）`
            : '跨公网统一入口（需先在运行配置开启）';
        }
      }
      if (!apiHostChanged && apiHost) apiHost.value = defaultHost();
      syncTransportUI();
      renderTokens(tokenData.tokens || []);
      setStatus('');
    } catch (error) {
      setStatus(error.message, true);
      if (error.status === 401) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
    }
  }

  window.loadPluginTokens = loadTokens;
  window.loadAdminServerNodes = loadServerNodes;
  window.getAdminServersList = () => serverNodes.slice();

  document.querySelector('#refresh-plugin-tokens')?.addEventListener('click', loadTokens);
  document.querySelector('#refresh-server-nodes')?.addEventListener('click', loadServerNodes);
  apiHost?.addEventListener('input', () => { apiHostChanged = true; });
  scope?.addEventListener('change', () => {
    if (!apiHostChanged && apiHost) apiHost.value = defaultHost();
  });
  transportSelect?.addEventListener('change', syncTransportUI);

  document.querySelector('#create-server-node')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const serverId = nodeServerIdInput?.value.trim() || '';
    const name = nodeNameInput?.value.trim() || '';
    const description = nodeDescInput?.value.trim() || '';
    const allowedCidrs = nodeCIDRsInput?.value.trim() || '';
    if (!serverId) {
      setNodeStatus('请填写节点 ID（仅允许字母、数字、下划线或短横线）。', true);
      nodeServerIdInput?.focus();
      return;
    }
    button.disabled = true;
    setNodeStatus('');
    try {
      await request('/api/admin/servers', 'POST', {
        action: 'create',
        serverId,
        name: name || serverId,
        description,
        allowedCidrs
      });
      if (nodeServerIdInput) nodeServerIdInput.value = '';
      if (nodeNameInput) nodeNameInput.value = '';
      if (nodeDescInput) nodeDescInput.value = '';
      if (nodeCIDRsInput) nodeCIDRsInput.value = '';
      await loadServerNodes();
      setNodeStatus(`节点 ${serverId} 创建成功。`);
    } catch (error) {
      setNodeStatus(error.message, true);
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#issue-plugin-token')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    button.disabled = true;
    if (issuedPanel) issuedPanel.hidden = true;
    if (snippet) snippet.textContent = '';
    setStatus('');
    try {
      const transport = transportSelect?.value === 'public' ? 'public' : 'lan';
      const targetServerId = serverSelect?.value || defaultServerId || 'default';
      const payload = {
        scope: scope?.value || 'all',
        serverId: targetServerId,
        transport,
        apiHost: transport === 'lan' ? (apiHost?.value.trim() || '') : ''
      };
      if (expiresAt?.value) payload.expiresAt = new Date(expiresAt.value).toISOString();
      const result = await request('/api/admin/plugin-tokens', 'POST', payload);
      const issued = result.token;
      const apiURL = transport === 'public' && result.publicURL ? result.publicURL : result.apiURL;
      if (snippet) {
        const nodeComment = window.GBCI18N?.t(`# 目标服务器节点: ${result.serverId || targetServerId}`) || `# 目标服务器节点: ${result.serverId || targetServerId}`;
        snippet.textContent = `${nodeComment}\napi-url: ${JSON.stringify(apiURL)}\nplugin-token: ${JSON.stringify(issued.secret)}`;
      }
      if (issuedPanel) issuedPanel.hidden = false;
      await loadTokens();
      setStatus(`已为节点 ${result.serverId || targetServerId} 签发令牌。明文只显示这一次，请立即保存配置。`);
    } catch (error) {
      setStatus(error.message, true);
      if (error.status === 401) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#copy-plugin-config')?.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(snippet?.textContent || '');
      setStatus('插件配置已复制。');
    } catch (_) {
      setStatus('浏览器未允许复制，请手动复制配置。', true);
    }
  });

  document.querySelector('#refresh-admin-api-keys')?.addEventListener('click', loadAdminAPIKeys);

  document.querySelector('#issue-admin-api-key')?.addEventListener('click', async event => {
    const button = event.currentTarget;
    const name = apiKeyNameInput?.value.trim() || '';
    const allowedCidrs = apiKeyCIDRsInput?.value.trim() || '';
    const scopes = Array.from(document.querySelectorAll('input[name="admin-api-key-scope"]:checked')).map(el => el.value);
    if (!name) {
      setAPIKeyStatus('请填写密钥名称。', true);
      apiKeyNameInput?.focus();
      return;
    }
    if (!scopes.length) {
      setAPIKeyStatus('请至少选择一个授权权限范围。', true);
      return;
    }
    button.disabled = true;
    if (apiKeyIssuedPanel) apiKeyIssuedPanel.hidden = true;
    if (apiKeySnippetEl) apiKeySnippetEl.textContent = '';
    lastIssuedAdminAPIKey = '';
    setAPIKeyStatus('');
    try {
      const payload = { action: 'issue', name, scopes, allowedCidrs };
      if (apiKeyExpiryInput?.value) payload.expiresAt = new Date(apiKeyExpiryInput.value).toISOString();
      const result = await request('/api/admin/api-keys', 'POST', payload);
      lastIssuedAdminAPIKey = result.apiKey || '';
      if (apiKeySnippetEl) {
        apiKeySnippetEl.textContent = `Authorization: Bearer ${lastIssuedAdminAPIKey}\nX-Admin-API-Key: ${lastIssuedAdminAPIKey}`;
      }
      if (apiKeyIssuedPanel) apiKeyIssuedPanel.hidden = false;
      if (apiKeyNameInput) apiKeyNameInput.value = '';
      if (apiKeyCIDRsInput) apiKeyCIDRsInput.value = '';
      if (apiKeyExpiryInput) apiKeyExpiryInput.value = '';
      await loadAdminAPIKeys();
      setAPIKeyStatus('管理员 API 密钥已签发。明文只显示这一次，请立即复制保存。');
    } catch (error) {
      setAPIKeyStatus(error.message, true);
      if (error.status === 401) {
        localStorage.removeItem(sessionKey);
        window.logout?.();
      }
    } finally {
      button.disabled = false;
    }
  });

  document.querySelector('#copy-admin-api-key')?.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(lastIssuedAdminAPIKey || apiKeySnippetEl?.textContent || '');
      setAPIKeyStatus('管理员 API 密钥已复制。');
    } catch (_) {
      setAPIKeyStatus('浏览器未允许复制，请手动复制密钥。', true);
    }
  });

})();
