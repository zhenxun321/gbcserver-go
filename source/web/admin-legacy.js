
            // 页面状态管理
            let isLoggedIn = false;
            let isAdmin = false;
            let currentEditingItem = null;
            let refreshTimer = null;
            let shopRefreshTimer = null;
            let shopRefreshRequestId = 0;
            let shopLastRefreshAt = 0;
            let latestShopItems = [];
            let latestShopCoupons = [];
            let latestMinecraftItems = [];
            let latestMinecraftCustomSet = new Set();
            let latestMinecraftShopNameMap = new Map();
            let latestMinecraftCatalogMeta = { source: 'builtin', sourceDetail: '内置静态列表', updatedAt: '', count: 0 };
            let minecraftItemsPromise = null;
            let latestMinecraftCatalogServerId = '';
            let minecraftItemsPromiseServerId = '';
            let activeMcPickerInput = null;
            let activeMcPickerIndex = -1;
            let activeMcPickerOptions = [];
            let currentPage = 'user-center';
            let itemImageUploadPromise = null;
            
            const dialogTriggers = new Map();
            let latestLeaderboardData = [];
            
            // 每日0点刷新签到状态：避免重复初始化多个定时器
            
            
            
            
            let userData = {
                username: '',
                password: '',
                avatar: 'data:image/svg+xml,%3Csvg xmlns=\'http://www.w3.org/2000/svg\' width=\'100\' height=\'100\' viewBox=\'0 0 100 100\'%3E%3Ccircle cx=\'50\' cy=\'40\' r=\'20\' fill=\'%233498db\'/%3E%3Ccircle cx=\'50\' cy=\'100\' r=\'40\' fill=\'%233498db\'/%3E%3C/svg%3E',
                status: '在线',
                points: 0,
                joinDate: '',
                lastLogin: '',
                serverStatus: '未登录',
                onlineTime: 0,
                signStatus: {
                    signedDays: [],
                    currentDay: new Date().getDate(),
                    consecutiveDays: 0
                }
            };

            // API基础URL
            const API_BASE_URL = '/api';
            const DEFAULT_ITEM_IMAGE = '/images/default_item.png';
            const DEFAULT_AVATAR_IMAGE = 'data:image/svg+xml,%3Csvg xmlns=\'http://www.w3.org/2000/svg\' width=\'100\' height=\'100\' viewBox=\'0 0 100 100\'%3E%3Ccircle cx=\'50\' cy=\'40\' r=\'20\' fill=\'%233498db\'/%3E%3Ccircle cx=\'50\' cy=\'100\' r=\'40\' fill=\'%233498db\'/%3E%3C/svg%3E';

            // 获取当前有效的 Web Session（玩家）或 Admin Session（管理员）
            
            function getAdminSession() {
                return localStorage.getItem('adminSession') || '';
            }


            // ---------- 安全渲染工具（防XSS） ----------
            function safeSetText(el, text) {
                el.textContent = (text === null || text === undefined) ? '' : String(text);
            }
            function apiUrl(params = {}) {
                const url = new URL(API_BASE_URL, window.location.origin);
                Object.entries(params).forEach(([key, value]) => {
                    if (value !== undefined && value !== null && value !== '') {
                        url.searchParams.set(key, String(value));
                    }
                });
                return `${url.pathname}${url.search}`;
            }
            function samePlayerName(a, b) {
                return String(a || '').trim().toLowerCase() === String(b || '').trim().toLowerCase();
            }
            function safeImageSrc(src, fallback = DEFAULT_ITEM_IMAGE) {
                if (!src) return fallback;
                try {
                    const u = new URL(String(src), window.location.href);
                    // 禁止 data: / javascript:
                    if (u.protocol !== 'http:' && u.protocol !== 'https:') return fallback;
                    return u.href;
                } catch (_) {
                    return fallback;
                }
            }
            function setImageFallback(img, fallback = DEFAULT_ITEM_IMAGE) {
                img.addEventListener('error', () => {
                    if (img.dataset.fallbackApplied === 'true') return;
                    img.dataset.fallbackApplied = 'true';
                    img.src = fallback;
                });
            }
            function formatSize(bytes) {
                const mb = Number(bytes || 0) / (1024 * 1024);
                return `${mb.toFixed(mb >= 10 ? 0 : 1)}MB`;
            }
            function updateItemImagePreview(src = '') {
                const preview = document.getElementById('item-image-preview');
                if (!preview) return;
                preview.dataset.fallbackApplied = 'false';
                preview.onerror = () => {
                    if (preview.dataset.fallbackApplied === 'true') return;
                    preview.dataset.fallbackApplied = 'true';
                    preview.src = DEFAULT_ITEM_IMAGE;
                };
                preview.src = safeImageSrc(src, DEFAULT_ITEM_IMAGE);
            }
            function setItemImageUploadStatus(message, isError = false) {
                const status = document.getElementById('item-image-upload-status');
                if (!status) return;
                status.textContent = message;
                status.classList.toggle('error', isError);
            }
            async function uploadItemImage(file) {
                if (!file) return;
                const session = getAdminSession();
                if (!session) {
                    showNotification('管理员会话已过期，请重新登录', 'error');
                    return;
                }

                const limit = window.__itemImageMaxBytes || (5 * 1024 * 1024);
                if (file.size > limit) {
                    showNotification(`商品图片不能超过${formatSize(limit)}`, 'error');
                    return;
                }

                const allowedTypes = new Set(['image/png', 'image/jpeg', 'image/jpg']);
                if (file.type && !allowedTypes.has(file.type)) {
                    showNotification('仅支持 PNG/JPG/JPEG 图片', 'error');
                    return;
                }

                try {
                    showLoading(true);
                    const form = new FormData();
                    form.append('file', file, file.name);
                    const response = await fetch('/api/uploadItemImage', {
                        method: 'POST',
                        headers: { 'X-Admin-Session': session },
                        body: form
                    });
                    const data = await response.json();
                    if (!data.success) {
                        showNotification(data.message || '商品图片上传失败', 'error');
                        return;
                    }

                    const imageInput = document.getElementById('item-image');
                    if (imageInput) imageInput.value = data.imageUrl || '';
                    updateItemImagePreview(data.imageUrl || '');
                    setItemImageUploadStatus(`已上传：${file.name}`);
                    showNotification('商品图片上传成功');
                    return data.imageUrl || '';
                } catch (error) {
                    console.error('商品图片上传失败:', error);
                    setItemImageUploadStatus('图片上传失败，请重新选择', true);
                    showNotification('商品图片上传失败', 'error');
                } finally {
                    showLoading(false);
                }
            }
            function appendIcon(button, iconClass, label = '') {
                const icon = document.createElement('i');
                icon.className = iconClass;
                icon.setAttribute('aria-hidden', 'true');
                button.appendChild(icon);
                if (label) {
                    button.appendChild(document.createTextNode(` ${label}`));
                }
            }
            function emailNodeId(username) {
                return `email-${String(username || '').replace(/[^a-zA-Z0-9_-]/g, '_')}`;
            }
            function getEmailSpan(username) {
                return document.getElementById(emailNodeId(username));
            }

            // 显示通知
            let notificationTimer = null;
            function showNotification(message, type = 'success') {
                const notification = document.getElementById('notification');
                notification.textContent = message;
                notification.className = `notification ${type} show`;

                // 清掉上一次的隐藏定时器，避免新通知被提前隐藏
                if (notificationTimer) clearTimeout(notificationTimer);
                notificationTimer = setTimeout(() => {
                    notification.classList.remove('show');
                    notificationTimer = null;
                }, 3000);
            }

            // 显示加载动画
            function showLoading(show) {
                const loadingOverlay = document.getElementById('loading-overlay');
                loadingOverlay.style.display = show ? 'flex' : 'none';
            }
            // 弹窗放到页面根部，避免内容区的动画或层叠上下文影响定位。
            function openDialog(id, focusSelector = '.close-button') {
                const modal = document.getElementById(id);
                dialogTriggers.set(id, document.activeElement);
                document.body.appendChild(modal);
                modal.style.display = 'flex';
                modal.setAttribute('aria-hidden', 'false');
                document.body.classList.add('modal-open');
                const content = modal.querySelector('.modal-body');
                if (content) content.scrollTop = 0;
                window.requestAnimationFrame(() => {
                    if (modal.getAttribute('aria-hidden') === 'false') {
                        modal.querySelector(focusSelector)?.focus({ preventScroll: true });
                    }
                });
            }

            function closeDialog(id) {
                const modal = document.getElementById(id);
                if (modal.getAttribute('aria-hidden') !== 'false') return;
                modal.style.display = 'none';
                modal.setAttribute('aria-hidden', 'true');
                document.body.classList.toggle('modal-open', Boolean(document.querySelector('.modal[aria-hidden="false"]')));
                const trigger = dialogTriggers.get(id);
                dialogTriggers.delete(id);
                if (trigger instanceof HTMLElement && trigger.getClientRects().length) trigger.focus({ preventScroll: true });
            }

            // 统一的 MD3 管理员二次确认弹窗（支持危险/警告/主色语义及高危防误触勾选）
            let activeConfirmResolve = null;
            window.confirmAdminAction = function confirmAdminAction(options = {}) {
                const modal = document.getElementById('admin-confirm-modal');
                if (!modal) {
                    return Promise.resolve(window.confirm(options.message || options.title || '确认继续？'));
                }
                if (activeConfirmResolve) {
                    activeConfirmResolve(false);
                    activeConfirmResolve = null;
                }
                const t = (text) => (window.GBCI18N?.t ? window.GBCI18N.t(text) : text);
                const tone = options.tone === 'warning' ? 'warning' : (options.tone === 'primary' ? 'primary' : 'danger');
                const titleEl = document.getElementById('admin-confirm-title');
                const msgEl = document.getElementById('admin-confirm-message');
                const iconWrap = document.getElementById('admin-confirm-icon-wrap');
                const iconEl = document.getElementById('admin-confirm-icon');
                const ackWrap = document.getElementById('admin-confirm-ack-wrap');
                const ackBox = document.getElementById('admin-confirm-ack');
                const ackText = document.getElementById('admin-confirm-ack-text');
                const cancelBtn = document.getElementById('admin-confirm-cancel');
                const okBtn = document.getElementById('admin-confirm-ok');
                const closeBtn = document.getElementById('admin-confirm-close');

                if (titleEl) titleEl.textContent = t(options.title || (tone === 'danger' ? '确认危险操作' : '确认操作'));
                if (msgEl) msgEl.textContent = t(options.message || '');
                if (cancelBtn) cancelBtn.textContent = t(options.cancelText || '取消');
                if (okBtn) {
                    okBtn.textContent = t(options.confirmText || '确认执行');
                    okBtn.className = tone === 'danger'
                        ? 'server-button danger-solid'
                        : (tone === 'warning' ? 'server-button warning' : 'login-button');
                }
                if (iconWrap) {
                    iconWrap.className = `modal-heading-icon ${tone === 'danger' ? 'is-danger' : (tone === 'warning' ? 'is-warning' : '')}`.trim();
                }
                if (iconEl) {
                    iconEl.className = tone === 'danger'
                        ? 'fas fa-triangle-exclamation'
                        : (tone === 'warning' ? 'fas fa-circle-exclamation' : 'fas fa-circle-check');
                }

                const needAck = Boolean(options.requireAck);
                if (ackWrap && ackBox) {
                    ackWrap.hidden = !needAck;
                    ackBox.checked = false;
                    if (ackText) ackText.textContent = t(options.ackText || '我已了解此操作后果并确认继续');
                }
                if (okBtn) okBtn.disabled = needAck;

                return new Promise((resolve) => {
                    activeConfirmResolve = resolve;

                    function cleanup(result) {
                        if (activeConfirmResolve !== resolve) return;
                        activeConfirmResolve = null;
                        cancelBtn?.removeEventListener('click', onCancel);
                        closeBtn?.removeEventListener('click', onCancel);
                        okBtn?.removeEventListener('click', onOk);
                        ackBox?.removeEventListener('change', onAckChange);
                        modal.removeEventListener('click', onBackdrop);
                        document.removeEventListener('keydown', onKeydown, true);
                        closeDialog('admin-confirm-modal');
                        resolve(result);
                    }
                    function onCancel() { cleanup(false); }
                    function onOk() {
                        if (needAck && ackBox && !ackBox.checked) return;
                        cleanup(true);
                    }
                    function onAckChange() {
                        if (okBtn && ackBox) okBtn.disabled = needAck && !ackBox.checked;
                    }
                    function onBackdrop(event) {
                        if (event.target === modal) cleanup(false);
                    }
                    function onKeydown(event) {
                        if (event.key === 'Escape') {
                            event.preventDefault();
                            event.stopPropagation();
                            cleanup(false);
                        }
                    }

                    cancelBtn?.addEventListener('click', onCancel);
                    closeBtn?.addEventListener('click', onCancel);
                    okBtn?.addEventListener('click', onOk);
                    ackBox?.addEventListener('change', onAckChange);
                    modal.addEventListener('click', onBackdrop);
                    document.addEventListener('keydown', onKeydown, true);
                    openDialog('admin-confirm-modal', '#admin-confirm-cancel');
                });
            };
            let latestAdminServers = [];

            function formatServerScopeLabel(serverId) {
                const sid = String(serverId || '').trim();
                if (!sid || sid === '*' || sid.toLowerCase() === 'all') return '全服通用';
                const found = latestAdminServers.find(item => item.serverId === sid);
                return found ? `${found.name || sid} (${sid})` : sid;
            }

            function populateAdminServerSelects(servers = latestAdminServers) {
                if (Array.isArray(servers)) latestAdminServers = servers.slice();
                const filterIds = ['shop-server-filter', 'coupon-server-filter'];
                filterIds.forEach(id => {
                    const select = document.getElementById(id);
                    if (!select) return;
                    const prev = select.value;
                    select.innerHTML = '';
                    const optAll = document.createElement('option');
                    optAll.value = 'all';
                    optAll.textContent = '全部服务器';
                    const optGlobal = document.createElement('option');
                    optGlobal.value = '__global__';
                    optGlobal.textContent = '全服通用';
                    select.append(optAll, optGlobal);
                    latestAdminServers.forEach(srv => {
                        const opt = document.createElement('option');
                        opt.value = srv.serverId;
                        opt.textContent = `${srv.name || srv.serverId} (${srv.serverId})`;
                        select.appendChild(opt);
                    });
                    if ([...select.options].some(opt => opt.value === prev)) {
                        select.value = prev;
                    }
                });
                const modalIds = ['item-server-id', 'coupon-server-id'];
                modalIds.forEach(id => {
                    const select = document.getElementById(id);
                    if (!select) return;
                    const desired = select.dataset.pendingServerId !== undefined
                        ? String(select.dataset.pendingServerId || '').trim()
                        : String(select.value || '').trim();
                    select.innerHTML = '';
                    const optGlobal = document.createElement('option');
                    optGlobal.value = '';
                    optGlobal.textContent = '全服通用（不限子服）';
                    select.appendChild(optGlobal);
                    latestAdminServers.forEach(srv => {
                        const opt = document.createElement('option');
                        opt.value = srv.serverId;
                        opt.textContent = `${srv.name || srv.serverId} (${srv.serverId})`;
                        select.appendChild(opt);
                    });
                    if (desired && ![...select.options].some(opt => opt.value === desired)) {
                        const fallbackOpt = document.createElement('option');
                        fallbackOpt.value = desired;
                        fallbackOpt.textContent = desired;
                        select.appendChild(fallbackOpt);
                    }
                    select.value = [...select.options].some(opt => opt.value === desired) ? desired : '';
                    delete select.dataset.pendingServerId;
                });
            }

            function setAdminModalServerValue(select, serverId) {
                if (!select) return;
                const target = String(serverId || '').trim();
                select.dataset.pendingServerId = target;
                if (target && ![...select.options].some(opt => opt.value === target)) {
                    const opt = document.createElement('option');
                    opt.value = target;
                    opt.textContent = target;
                    select.appendChild(opt);
                }
                select.value = target;
            }

            window.addEventListener('gbcserver:serversupdated', event => {
                populateAdminServerSelects(event?.detail?.servers || []);
                if (Array.isArray(latestShopItems) && latestShopItems.length) renderShopItems(latestShopItems);
                if (Array.isArray(latestShopCoupons) && latestShopCoupons.length) renderCoupons(latestShopCoupons);
            });

            function ensureAdminServersLoaded() {
                const cached = typeof window.getAdminServersList === 'function' ? window.getAdminServersList() : [];
                if (cached.length) {
                    populateAdminServerSelects(cached);
                    return;
                }
                if (typeof window.loadAdminServerNodes === 'function') {
                    window.loadAdminServerNodes().then(list => populateAdminServerSelects(list || [])).catch(() => {});
                }
            }

            function onModalServerScopeChange(selectEl) {
                if (selectEl) delete selectEl.dataset.pendingServerId;
                const serverId = String(selectEl?.value || '').trim();
                loadMinecraftItems({ force: true, serverId });
            }

            // 打开商品弹窗
            function openItemModal(item = null) {
                currentEditingItem = item;
                const modal = document.getElementById('item-modal');
                const title = document.getElementById('item-modal-title');
                const imageUpload = document.getElementById('item-image-upload');
                if (imageUpload) imageUpload.value = '';
                itemImageUploadPromise = null;

                const serverSelect = document.getElementById('item-server-id');
                if (item) {
                    title.textContent = '编辑商品';
                    document.getElementById('item-name').value = item.name || '';
                    document.getElementById('item-id').value = item.itemId || '';
                    document.getElementById('item-amount').value = (item.amount ?? 1);
                    document.getElementById('item-points').value = item.points ?? '';
                    document.getElementById('item-stock').value = (item.stock === null ? '' : (item.stock ?? ''));
                    document.getElementById('item-image').value = item.image || '';
                    document.getElementById('item-description').value = item.description || '';
                    setAdminModalServerValue(serverSelect, item.serverId || '');
                } else {
                    title.textContent = '添加商品';
                    document.getElementById('item-name').value = '';
                    document.getElementById('item-id').value = '';
                    document.getElementById('item-amount').value = 1;
                    document.getElementById('item-points').value = '';
                    document.getElementById('item-stock').value = '';
                    document.getElementById('item-image').value = '';
                    document.getElementById('item-description').value = '';
                    setAdminModalServerValue(serverSelect, '');
                }
                ensureAdminServersLoaded();
                updateItemImagePreview(document.getElementById('item-image').value);
                setItemImageUploadStatus(item ? '当前图片已保存，可选择新文件替换' : '未选择图片，保存时使用默认图片');
                const selectedServerId = String(item?.serverId || '').trim();
                loadMinecraftItems({ force: selectedServerId !== latestMinecraftCatalogServerId, serverId: selectedServerId });
                attachMinecraftItemPicker(document.getElementById('item-id'));

                openDialog('item-modal', '#item-name');
            }

            // 关闭商品弹窗
            function closeItemModal() {
                closeMinecraftItemPicker();
                closeDialog('item-modal');
                currentEditingItem = null;
            }

            // 保存商品
            // 保存商品
            async function saveShopItem() {
                const name = document.getElementById('item-name').value.trim();
                const rawItemId = document.getElementById('item-id').value.trim();
                const itemId = normalizeCouponItemId(rawItemId);
                const amount = parseInt(document.getElementById('item-amount').value, 10) || 1;
                const points = parseInt(document.getElementById('item-points').value, 10);
                const stockRaw = document.getElementById('item-stock').value;
                const stock = (stockRaw === '' ? null : parseInt(stockRaw, 10));
                let image = document.getElementById('item-image').value.trim();
                const description = document.getElementById('item-description').value.trim();

                if (itemImageUploadPromise) {
                    await itemImageUploadPromise;
                    itemImageUploadPromise = null;
                    image = document.getElementById('item-image').value.trim();
                }

                if (!name || !rawItemId || !Number.isFinite(points)) {
                    showNotification('请填写必填字段（名称/物品ID/积分）', 'error');
                    return;
                }
                if (!itemId) {
                    showNotification('请输入有效的MC物品ID（例如 minecraft:diamond）', 'error');
                    return;
                }
                document.getElementById('item-id').value = itemId;
                if (!Number.isFinite(amount) || amount <= 0) {
                    showNotification('物品数量不合法', 'error');
                    return;
                }
                if (stock !== null && (!Number.isFinite(stock) || stock < 0)) {
                    showNotification('库存不合法（留空代表无限库存）', 'error');
                    return;
                }

                const session = getAdminSession();
                if (!session) {
                    showNotification('管理员会话已过期，请重新登录', 'error');
                    return;
                }

                const method = currentEditingItem ? 'updateShopItem' : 'addShopItem';
                const serverId = String(document.getElementById('item-server-id')?.value || '').trim();
                const body = currentEditingItem
                    ? { id: currentEditingItem.id, name, itemId, amount, points, stock, image, description, serverId }
                    : { name, itemId, amount, points, stock, image, description, serverId };

                try {
                    showLoading(true);
                    const response = await fetch(apiUrl({ method }), {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify(body)
                    });

                    const data = await response.json();
                    if (data.success) {
                        showNotification(`商品${currentEditingItem ? '更新' : '添加'}成功`);
                        closeItemModal();
                        await refreshShop({ silent: true });
                        loadMinecraftItems({ force: true });
                    } else {
                        showNotification(`操作失败: ${data.message || '未知错误'}`, 'error');
                    }
                } catch (error) {
                    console.error('保存商品失败:', error);
                    showNotification('保存失败', 'error');
                } finally {
                    showLoading(false);
                }
            }

            // 删除商品

            async function deleteItem(itemId) {
                const ok = await window.confirmAdminAction({
                    title: '确认删除商品',
                    message: '确定要删除这个商品吗？删除后无法恢复。',
                    confirmText: '确认删除',
                    tone: 'danger'
                });
                if (!ok) return;

                const session = getAdminSession();
                if (!session) {
                    showNotification('管理员会话已过期，请重新登录', 'error');
                    return;
                }

                try {
                    showLoading(true);
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({ method: 'deleteShopItem', itemId })
                    });
                    const data = await response.json();

                    if (data.success) {
                        showNotification('商品已删除');
                        await refreshShop({ silent: true });
                    } else {
                        showNotification(data.message || '删除失败', 'error');
                    }
                } catch (error) {
                    console.error('删除商品失败:', error);
                    showNotification('删除失败', 'error');
                } finally {
                    showLoading(false);
                }
            }

            
            function normalizeCouponItemId(value) {
                const raw = String(value || '').trim().toLowerCase().replace(/\s+/g, '_');
                if (!raw) return '';
                if ((raw.match(/:/g) || []).length > 1) return '';
                if (!/^[a-z0-9_.-]+(?::[a-z0-9_.-]+)?$/.test(raw)) return '';
                return raw.includes(':') ? raw : `minecraft:${raw}`;
            }

            function normalizeCouponAmount(value) {
                const amount = Number(value);
                const maxAmount = window.__couponItemMaxAmount || 2304;
                if (!Number.isInteger(amount) || amount < 1 || amount > maxAmount) return null;
                return amount;
            }

            function getMinecraftItemLabel(itemId) {
                const normalized = normalizeCouponItemId(itemId) || String(itemId || '').trim();
                if (!normalized) return '';
                const shortName = normalized.replace(/^minecraft:/, '').replace(/_/g, ' ');
                return normalized.startsWith('minecraft:') ? `${shortName} (${normalized})` : normalized;
            }

            function applyMinecraftCatalogPayload(data, serverId = '') {
                latestMinecraftCatalogServerId = String(serverId || '').trim();
                const seen = new Set();
                latestMinecraftItems = (Array.isArray(data?.items) ? data.items : [])
                    .map(normalizeCouponItemId)
                    .filter(itemId => {
                        if (!itemId || seen.has(itemId)) return false;
                        seen.add(itemId);
                        return true;
                    })
                    .sort((a, b) => a.localeCompare(b));

                latestMinecraftCustomSet = new Set(
                    (Array.isArray(data?.customItems) ? data.customItems : [])
                        .map(normalizeCouponItemId)
                        .filter(Boolean)
                );

                latestMinecraftShopNameMap = new Map();
                (Array.isArray(data?.shopItems) ? data.shopItems : []).forEach(entry => {
                    const id = normalizeCouponItemId(entry?.itemId);
                    const name = String(entry?.name || '').trim();
                    if (!id || !name) return;
                    const names = latestMinecraftShopNameMap.get(id) || [];
                    if (!names.includes(name)) {
                        names.push(name);
                        latestMinecraftShopNameMap.set(id, names);
                    }
                });

                latestMinecraftCatalogMeta = {
                    source: String(data?.meta?.source || 'builtin'),
                    sourceDetail: String(data?.meta?.sourceDetail || '内置静态列表'),
                    updatedAt: String(data?.meta?.updatedAt || ''),
                    count: latestMinecraftItems.length
                };
                updateMinecraftCatalogBars();
                if (activeMcPickerInput) {
                    renderMinecraftItemPicker(activeMcPickerInput);
                }
                return latestMinecraftItems;
            }

            function formatMinecraftCatalogStatus() {
                const count = latestMinecraftItems.length;
                if (!count) return '物品库尚未加载，可直接输入物品 ID 或点击同步';
                const source = latestMinecraftCatalogMeta.source;
                const detail = latestMinecraftCatalogMeta.sourceDetail;
                let sourceLabel = '内置列表';
                if (source === 'plugin') {
                    sourceLabel = detail ? `插件实时同步 (${detail})` : '插件实时同步';
                } else if (source === 'online') {
                    sourceLabel = detail ? `在线同步 (${detail})` : '在线同步';
                } else if (source === 'manual') {
                    sourceLabel = detail ? `手动导入 (${detail})` : '手动导入';
                }
                const customCount = latestMinecraftCustomSet.size;
                const customSuffix = customCount > 0 ? ` · 含 ${customCount} 项自定义` : '';
                return `物品库：${count} 项 · ${sourceLabel}${customSuffix}`;
            }

            function updateMinecraftCatalogBars() {
                const text = formatMinecraftCatalogStatus();
                document.querySelectorAll('[data-mc-catalog-status]').forEach(el => {
                    el.textContent = text;
                });
            }

            async function loadMinecraftItems({ force = false, serverId = '' } = {}) {
                const normalizedServerId = String(serverId || '').trim();
                if (!force && normalizedServerId === latestMinecraftCatalogServerId && latestMinecraftItems.length) {
                    updateMinecraftCatalogBars();
                    return latestMinecraftItems;
                }
                if (!force && minecraftItemsPromise && normalizedServerId === minecraftItemsPromiseServerId) return minecraftItemsPromise;

                const session = getAdminSession();
                const loader = (async () => {
                    if (session) {
                        try {
                            const url = normalizedServerId
                                ? `/api/admin/minecraft-items?serverId=${encodeURIComponent(normalizedServerId)}`
                                : '/api/admin/minecraft-items';
                            const response = await fetch(url, {
                                cache: 'no-store',
                                headers: { 'X-Admin-Session': session }
                            });
                            if (response.ok) {
                                const data = await response.json();
                                if (data && data.success) {
                                    return applyMinecraftCatalogPayload(data, normalizedServerId);
                                }
                            }
                        } catch (error) {
                            console.warn('动态加载MC物品库失败，回退内置列表:', error);
                        }
                    }
                    try {
                        const fallbackResp = await fetch('/minecraft-items.json', { cache: 'no-cache' });
                        if (!fallbackResp.ok) throw new Error(`HTTP ${fallbackResp.status}`);
                        const fallbackItems = await fallbackResp.json();
                        return applyMinecraftCatalogPayload({
                            items: fallbackItems,
                            meta: { source: 'builtin', sourceDetail: '内置静态列表' }
                        }, normalizedServerId);
                    } catch (error) {
                        console.warn('加载内置MC物品列表失败:', error);
                        return applyMinecraftCatalogPayload({ items: [], meta: { source: 'builtin', sourceDetail: '加载失败' } }, normalizedServerId);
                    }
                })().finally(() => {
                    if (minecraftItemsPromise === loader) {
                        minecraftItemsPromise = null;
                        minecraftItemsPromiseServerId = '';
                    }
                });

                minecraftItemsPromise = loader;
                minecraftItemsPromiseServerId = normalizedServerId;
                return loader;
            }

            async function syncMinecraftItemsCatalog(triggerBtn) {
                const session = getAdminSession();
                if (!session) {
                    showNotification('管理员会话已过期，请重新登录', 'error');
                    return;
                }
                if (latestMinecraftCatalogMeta.source === 'plugin') {
                    const confirmText = window.GBCI18N?.t('当前物品库来自 MC 插件实时同步，手动拉取在线原版列表将覆盖插件同步结果（不含 Mod 物品）。确定继续吗？')
                        || '当前物品库来自 MC 插件实时同步，手动拉取在线原版列表将覆盖插件同步结果（不含 Mod 物品）。确定继续吗？';
                    if (!window.confirm(confirmText)) {
                        return;
                    }
                }
                const buttons = Array.from(document.querySelectorAll('.mc-catalog-sync-btn'));
                buttons.forEach(btn => {
                    btn.disabled = true;
                    btn.classList.add('is-syncing');
                });
                try {
                    const modal = triggerBtn?.closest?.('.modal');
                    const modalServerId = String(modal?.querySelector('#item-server-id, #coupon-server-id')?.value || '').trim();
                    const response = await fetch('/api/admin/minecraft-items/sync', {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify(modalServerId ? { serverId: modalServerId } : {})
                    });
                    const data = await response.json().catch(() => ({}));
                    if (response.ok && data.success) {
                        applyMinecraftCatalogPayload(data, modalServerId);
                        showNotification(data.message || `物品库已同步，共 ${latestMinecraftItems.length} 项`);
                    } else {
                        showNotification(data.message || '同步物品库失败', 'error');
                    }
                } catch (error) {
                    console.error('同步物品库失败:', error);
                    showNotification('同步物品库请求失败，请检查网络或使用插件自动同步', 'error');
                } finally {
                    buttons.forEach(btn => {
                        btn.disabled = false;
                        btn.classList.remove('is-syncing');
                    });
                }
            }

            async function addCustomMinecraftItem(itemId) {
                const normalized = normalizeCouponItemId(itemId);
                const session = getAdminSession();
                if (!normalized || !session) return;
                try {
                    const response = await fetch('/api/admin/minecraft-items/custom', {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({ action: 'add', itemId: normalized })
                    });
                    const data = await response.json().catch(() => ({}));
                    if (response.ok && data.success) {
                        applyMinecraftCatalogPayload(data);
                        showNotification(`已将 ${normalized} 加入自定义物品库`);
                    }
                } catch (error) {
                    console.warn('保存自定义物品ID失败:', error);
                }
            }

            function ensureMinecraftItemPickerPopover() {
                let popover = document.getElementById('mc-item-picker-popover');
                if (popover) return popover;
                popover = document.createElement('div');
                popover.id = 'mc-item-picker-popover';
                popover.className = 'mc-item-picker-popover';
                popover.setAttribute('role', 'listbox');
                popover.addEventListener('mousedown', (e) => {
                    // 阻止点击下拉项时输入框提前失焦关闭浮层
                    e.preventDefault();
                });
                document.body.appendChild(popover);

                window.addEventListener('resize', () => {
                    if (activeMcPickerInput) positionMinecraftItemPicker(activeMcPickerInput);
                });
                window.addEventListener('scroll', () => {
                    if (activeMcPickerInput) positionMinecraftItemPicker(activeMcPickerInput);
                }, true);
                document.addEventListener('mousedown', (e) => {
                    if (!activeMcPickerInput) return;
                    if (e.target === activeMcPickerInput || popover.contains(e.target)) return;
                    closeMinecraftItemPicker();
                });
                return popover;
            }

            function positionMinecraftItemPicker(input) {
                const popover = document.getElementById('mc-item-picker-popover');
                if (!popover || !input) return;
                const rect = input.getBoundingClientRect();
                const viewportH = window.innerHeight || document.documentElement.clientHeight;
                const viewportW = window.innerWidth || document.documentElement.clientWidth;
                const width = Math.max(rect.width, 280);
                const left = Math.max(8, Math.min(rect.left, viewportW - width - 8));
                const spaceBelow = viewportH - rect.bottom - 12;
                const maxH = Math.min(290, Math.max(150, spaceBelow));

                popover.style.width = `${width}px`;
                popover.style.left = `${left}px`;
                if (spaceBelow < 180 && rect.top > spaceBelow) {
                    popover.style.top = 'auto';
                    popover.style.bottom = `${viewportH - rect.top + 6}px`;
                    popover.style.maxHeight = `${Math.min(290, rect.top - 16)}px`;
                } else {
                    popover.style.bottom = 'auto';
                    popover.style.top = `${rect.bottom + 6}px`;
                    popover.style.maxHeight = `${maxH}px`;
                }
            }

            function closeMinecraftItemPicker() {
                const popover = document.getElementById('mc-item-picker-popover');
                if (popover) popover.classList.remove('is-open');
                activeMcPickerInput = null;
                activeMcPickerIndex = -1;
                activeMcPickerOptions = [];
            }

            function searchMinecraftItems(rawQuery) {
                const query = String(rawQuery || '').trim().toLowerCase();
                const underscoreQuery = query.replace(/\s+/g, '_');
                const matches = [];

                for (let i = 0; i < latestMinecraftItems.length; i++) {
                    const itemId = latestMinecraftItems[i];
                    const shortId = itemId.replace(/^minecraft:/, '');
                    const shopNames = latestMinecraftShopNameMap.get(itemId) || [];
                    const shopText = shopNames.join(' ').toLowerCase();

                    if (!query) {
                        const boost = shopNames.length > 0 ? 0 : (latestMinecraftCustomSet.has(itemId) ? 1 : 2);
                        matches.push({ itemId, shortId, shopNames, score: boost });
                        continue;
                    }

                    let score = 99;
                    if (itemId === underscoreQuery || shortId === underscoreQuery) {
                        score = 0;
                    } else if (shortId.startsWith(underscoreQuery) || itemId.startsWith(underscoreQuery)) {
                        score = 1;
                    } else if (shopText && shopText.includes(query)) {
                        score = 2;
                    } else if (shortId.includes(underscoreQuery) || itemId.includes(underscoreQuery)) {
                        score = 3;
                    } else {
                        continue;
                    }
                    if (shopNames.length > 0 && score > 0) {
                        score -= 0.25;
                    }
                    matches.push({ itemId, shortId, shopNames, score });
                }

                matches.sort((a, b) => a.score - b.score || a.itemId.localeCompare(b.itemId));
                return matches.slice(0, 40);
            }

            function selectMinecraftPickerOption(input, option) {
                if (!input || !option) return;
                input.value = option.itemId;
                input.dispatchEvent(new Event('input', { bubbles: true }));
                input.dispatchEvent(new Event('change', { bubbles: true }));
                if (option.isAddCustom) {
                    addCustomMinecraftItem(option.itemId);
                }
                closeMinecraftItemPicker();
            }

            function renderMinecraftItemPicker(input) {
                const popover = ensureMinecraftItemPickerPopover();
                const rawQuery = input.value;
                const normalizedQuery = normalizeCouponItemId(rawQuery);
                const matches = searchMinecraftItems(rawQuery);
                const options = matches.map(m => ({
                    itemId: m.itemId,
                    shortId: m.shortId,
                    shopNames: m.shopNames,
                    isCustom: latestMinecraftCustomSet.has(m.itemId),
                    isAddCustom: false
                }));

                const exactExists = normalizedQuery && latestMinecraftItems.includes(normalizedQuery);
                if (normalizedQuery && !exactExists) {
                    options.push({
                        itemId: normalizedQuery,
                        shortId: normalizedQuery.replace(/^minecraft:/, ''),
                        shopNames: [],
                        isCustom: true,
                        isAddCustom: true
                    });
                }

                activeMcPickerInput = input;
                activeMcPickerOptions = options;
                activeMcPickerIndex = options.length > 0 ? 0 : -1;

                popover.innerHTML = '';
                const list = document.createElement('div');
                list.className = 'mc-picker-list';

                if (options.length === 0) {
                    const empty = document.createElement('div');
                    empty.className = 'mc-picker-empty';
                    empty.textContent = latestMinecraftItems.length
                        ? '未找到匹配物品，可直接输入合法物品 ID（如 namespace:item_id）'
                        : '物品库加载中…';
                    list.appendChild(empty);
                } else {
                    options.forEach((opt, idx) => {
                        const btn = document.createElement('button');
                        btn.type = 'button';
                        btn.className = 'mc-picker-item' + (idx === activeMcPickerIndex ? ' is-active' : '') + (opt.isAddCustom ? ' mc-picker-add-custom' : '');
                        btn.setAttribute('role', 'option');

                        const main = document.createElement('span');
                        main.className = 'mc-picker-main';
                        const idEl = document.createElement('span');
                        idEl.className = 'mc-picker-id';
                        idEl.textContent = opt.isAddCustom ? `+ 使用并记住自定义 ID: ${opt.itemId}` : opt.itemId;
                        main.appendChild(idEl);

                        if (!opt.isAddCustom) {
                            const sub = document.createElement('span');
                            sub.className = 'mc-picker-sub';
                            sub.textContent = opt.shopNames.length
                                ? `商城：${opt.shopNames.join(' / ')}`
                                : opt.shortId.replace(/_/g, ' ');
                            main.appendChild(sub);
                        }
                        btn.appendChild(main);

                        const badges = document.createElement('span');
                        badges.className = 'mc-picker-badges';
                        if (opt.shopNames.length) {
                            const b = document.createElement('span');
                            b.className = 'mc-picker-badge';
                            b.textContent = '商城';
                            badges.appendChild(b);
                        }
                        if (opt.isCustom && !opt.isAddCustom) {
                            const b = document.createElement('span');
                            b.className = 'mc-picker-badge is-custom';
                            b.textContent = '自定义';
                            badges.appendChild(b);
                        }
                        if (badges.childElementCount > 0) {
                            btn.appendChild(badges);
                        }

                        btn.addEventListener('mouseenter', () => {
                            activeMcPickerIndex = idx;
                            updateMinecraftPickerActiveClass(list);
                        });
                        btn.addEventListener('click', () => selectMinecraftPickerOption(input, opt));
                        list.appendChild(btn);
                    });
                }

                popover.appendChild(list);
                positionMinecraftItemPicker(input);
                popover.classList.add('is-open');
            }

            function updateMinecraftPickerActiveClass(listEl) {
                if (!listEl) return;
                const nodes = listEl.querySelectorAll('.mc-picker-item');
                nodes.forEach((node, idx) => {
                    const active = idx === activeMcPickerIndex;
                    node.classList.toggle('is-active', active);
                    if (active) node.scrollIntoView({ block: 'nearest' });
                });
            }

            function attachMinecraftItemPicker(input) {
                if (!input || input.dataset.mcPickerBound === '1') return input;
                input.dataset.mcPickerBound = '1';
                input.autocomplete = 'off';
                input.removeAttribute('list');

                const openPicker = () => {
                    loadMinecraftItems();
                    renderMinecraftItemPicker(input);
                };

                input.addEventListener('focus', openPicker);
                input.addEventListener('click', openPicker);
                input.addEventListener('input', () => renderMinecraftItemPicker(input));
                input.addEventListener('keydown', (e) => {
                    if (activeMcPickerInput !== input || !activeMcPickerOptions.length) return;
                    const listEl = document.querySelector('#mc-item-picker-popover .mc-picker-list');
                    if (e.key === 'ArrowDown') {
                        e.preventDefault();
                        activeMcPickerIndex = (activeMcPickerIndex + 1) % activeMcPickerOptions.length;
                        updateMinecraftPickerActiveClass(listEl);
                    } else if (e.key === 'ArrowUp') {
                        e.preventDefault();
                        activeMcPickerIndex = (activeMcPickerIndex - 1 + activeMcPickerOptions.length) % activeMcPickerOptions.length;
                        updateMinecraftPickerActiveClass(listEl);
                    } else if (e.key === 'Enter' && activeMcPickerIndex >= 0) {
                        e.preventDefault();
                        selectMinecraftPickerOption(input, activeMcPickerOptions[activeMcPickerIndex]);
                    } else if (e.key === 'Escape') {
                        e.preventDefault();
                        e.stopPropagation();
                        closeMinecraftItemPicker();
                    }
                });
                input.addEventListener('blur', () => {
                    const normalized = normalizeCouponItemId(input.value);
                    if (normalized) input.value = normalized;
                    if (activeMcPickerInput === input) {
                        setTimeout(() => {
                            if (activeMcPickerInput === input && document.activeElement !== input) {
                                closeMinecraftItemPicker();
                            }
                        }, 120);
                    }
                });
                return input;
            }

            function createMinecraftItemInput(initialValue = '') {
                const input = document.createElement('input');
                input.type = 'text';
                input.className = 'bundle-item-id input';
                input.title = '输入或搜索MC物品ID / 商城商品名';
                input.placeholder = ' ';
                input.autocomplete = 'off';
                input.value = normalizeCouponItemId(initialValue) || String(initialValue || '').trim();
                attachMinecraftItemPicker(input);
                return input;
            }

            function createBundleItemRow(initialValue = '', initialAmount = 1) {
                const row = document.createElement('div');
                row.className = 'bundle-item';

                const itemGroup = document.createElement('div');
                itemGroup.className = 'group bundle-field select-field';
                const itemSelect = createMinecraftItemInput(initialValue);
                const itemLabel = document.createElement('label');
                itemLabel.textContent = 'MC物品ID';
                itemGroup.appendChild(itemSelect);
                itemGroup.insertAdjacentHTML('beforeend', '<span class="highlight"></span><span class="bar"></span>');
                itemGroup.appendChild(itemLabel);

                const amountGroup = document.createElement('div');
                amountGroup.className = 'group bundle-field';
                amountGroup.innerHTML = '<input class="bundle-item-amount input" min="1" placeholder=" " title="数量" type="number" value="1"><span class="highlight"></span><span class="bar"></span><label>数量</label>';
                const amountInput = amountGroup.querySelector('.bundle-item-amount');
                amountInput.value = Math.max(1, parseInt(initialAmount, 10) || 1);

                const removeButton = document.createElement('button');
                removeButton.type = 'button';
                removeButton.className = 'bundle-remove';
                appendIcon(removeButton, 'fas fa-trash-can');
                removeButton.title = '移除此物品';
                removeButton.setAttribute('aria-label', '移除此物品');
                removeButton.addEventListener('click', () => removeBundleItem(removeButton));

                row.appendChild(itemGroup);
                row.appendChild(amountGroup);
                row.appendChild(removeButton);
                return row;
            }

            // 添加礼包物品行
            function addBundleItem() {
                const container = document.getElementById('bundle-items-container');
                if (container) container.appendChild(createBundleItemRow());
            }

            // 移除礼包物品行，至少保留一行方便继续填写。
            function removeBundleItem(button) {
                const row = button?.closest('.bundle-item');
                const container = document.getElementById('bundle-items-container');
                if (!row || !container) return;
                if (container.children.length <= 1) {
                    const select = row.querySelector('.bundle-item-id');
                    const amount = row.querySelector('.bundle-item-amount');
                    if (select) select.value = '';
                    if (amount) amount.value = 1;
                    return;
                }
                row.remove();
            }

            function updateShopSummary(items = latestShopItems, coupons = latestShopCoupons) {
                const total = Array.isArray(items) ? items.length : 0;
                const available = (items || []).filter(item => {
                    const unlimited = item.stock === null || item.stock === undefined || item.stock === '';
                    return unlimited || Number(item.stock) > 0;
                }).length;
                const couponTotal = Array.isArray(coupons) ? coupons.length : 0;
                const totalNode = document.getElementById('shop-total-count');
                const availableNode = document.getElementById('shop-available-count');
                const couponNode = document.getElementById('shop-coupon-count');
                if (totalNode) totalNode.textContent = String(total);
                if (availableNode) availableNode.textContent = String(available);
                if (couponNode) couponNode.textContent = String(couponTotal);
            }

            function updateShopRefreshMeta(visibleCount = latestShopItems.length) {
                const statusNode = document.getElementById('shop-sync-status');
                const countNode = document.getElementById('shop-item-count');
                if (statusNode) statusNode.textContent = `已同步 ${new Date().toLocaleTimeString()}`;
                if (countNode) {
                    const total = latestShopItems.length;
                    countNode.textContent = visibleCount === total
                        ? `${total} 件商品`
                        : `显示 ${visibleCount} / ${total} 件商品`;
                }
            }

            function startShopAutoRefresh() {
                if (shopRefreshTimer) clearInterval(shopRefreshTimer);
                shopRefreshTimer = null;
                if (!isLoggedIn || currentPage !== 'shop') return;
                shopRefreshTimer = setInterval(() => {
                    if (document.visibilityState === 'visible' && currentPage === 'shop') {
                        refreshShop({ silent: true });
                    }
                }, 30000);
            }

            function stopShopAutoRefresh() {
                if (shopRefreshTimer) clearInterval(shopRefreshTimer);
                shopRefreshTimer = null;
            }

            function refreshShopOnResume() {
                if (!isLoggedIn || currentPage !== 'shop' || document.visibilityState !== 'visible') return;
                if (Date.now() - shopLastRefreshAt < 1000) return;
                refreshShop({ silent: true });
            }

            // 刷新商城；所有库存、积分和兑换码状态均以服务端响应为准。
            async function refreshShop({ silent = false } = {}) {
                const requestId = ++shopRefreshRequestId;
                if (!silent) showLoading(true);

                try {
                    const itemHeaders = { 'Content-Type': 'application/json' };
                    if (isAdmin) itemHeaders['X-Admin-Session'] = getAdminSession();
                    const itemRequest = fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: itemHeaders,
                        body: JSON.stringify({ method: 'getShopItems' }),
                        cache: 'no-store'
                    });
                    const requests = [itemRequest];

                    if (isAdmin) {
                        requests.push(fetch(API_BASE_URL, {
                            method: 'POST',
                            headers: { 'Content-Type': 'application/json', 'X-Admin-Session': getAdminSession() },
                            body: JSON.stringify({ method: 'getCoupons' }),
                            cache: 'no-store'
                        }));
                    }

                    const responses = await Promise.all(requests);
                    const data = await responses[0].json();
                    const couponData = isAdmin && responses[1] ? await responses[1].json() : null;

                    if (requestId !== shopRefreshRequestId) return;
                    const disabledBanner = document.getElementById('shop-admin-disabled-banner');
                    if (disabledBanner) disabledBanner.hidden = data.shopEnabled !== false;
                    if (!data.success) throw new Error(data.message || '获取商品列表失败');

                    latestShopItems = Array.isArray(data.items) ? data.items : [];
                    renderShopItems(latestShopItems);

                    if (isAdmin) {
                        if (!couponData?.success) {
                            throw new Error(couponData?.message || '获取兑换码列表失败');
                        }
                        latestShopCoupons = Array.isArray(couponData.coupons) ? couponData.coupons : [];
                        renderCoupons(latestShopCoupons);
                        const management = document.getElementById('coupon-management');
                        if (management) management.style.display = 'grid';
                    }

                    updateShopSummary(latestShopItems, latestShopCoupons);
                    shopLastRefreshAt = Date.now();
                    if (document.getElementById('shop-item-search')) {
                        updateShopRefreshMeta(document.querySelectorAll('#shop-items-grid .shop-item-card').length);
                    }
                } catch (error) {
                    console.error('刷新商城失败:', error);
                    const statusNode = document.getElementById('shop-sync-status');
                    if (statusNode && requestId === shopRefreshRequestId) {
                        statusNode.textContent = '同步失败，请重试';
                    }
                    if (!silent && requestId === shopRefreshRequestId) {
                        showNotification(`刷新商城失败: ${error.message}`, 'error');
                    }
                } finally {
                    if (!silent && requestId === shopRefreshRequestId) showLoading(false);
                }
            }

            document.addEventListener('visibilitychange', refreshShopOnResume);
            window.addEventListener('focus', refreshShopOnResume);
            function copyCouponCode() {
                const couponCode = document.getElementById('coupon-code').textContent;
                copyText(couponCode).then(() => {
                    showNotification('兑换码已复制到剪贴板！');
                }).catch(() => {
                    showNotification('复制失败，请手动复制', 'error');
                });
            }

            async function copyText(text) {
                const value = String(text || '');
                if (!value) return;
                if (navigator.clipboard?.writeText) {
                    await navigator.clipboard.writeText(value);
                    return;
                }
                const input = document.createElement('textarea');
                input.value = value;
                input.style.position = 'fixed';
                input.style.opacity = '0';
                document.body.appendChild(input);
                input.select();
                document.execCommand('copy');
                input.remove();
            }

            function applyShopFilters() {
                renderShopItems(latestShopItems);
            }

            // 渲染商品列表
            // 渲染商品列表（安全：不使用 innerHTML 注入不可信数据）
            function renderShopItems(items) {
                const grid = document.getElementById('shop-items-grid');
                if (!grid) return;
                grid.innerHTML = '';

                const search = String(document.getElementById('shop-item-search')?.value || '').trim().toLowerCase();
                const stockFilter = document.getElementById('shop-stock-filter')?.value || 'all';
                const serverFilter = document.getElementById('shop-server-filter')?.value || 'all';
                const sortMode = document.getElementById('shop-sort')?.value || 'default';
                const sourceItems = Array.isArray(items) ? items : [];
                const visibleItems = sourceItems.filter(item => {
                    const name = String(item.name || '').toLowerCase();
                    const itemId = String(item.itemId || '').toLowerCase();
                    const matchesSearch = !search || name.includes(search) || itemId.includes(search);
                    const unlimited = item.stock === null || item.stock === undefined || item.stock === '';
                    const stock = unlimited ? null : Number(item.stock);
                    const matchesStock = stockFilter === 'all'
                        || (stockFilter === 'unlimited' && unlimited)
                        || (stockFilter === 'available' && (unlimited || stock > 0))
                        || (stockFilter === 'soldout' && !unlimited && (!Number.isFinite(stock) || stock <= 0));
                    const itemServer = String(item.serverId || '').trim();
                    const matchesServer = serverFilter === 'all'
                        || (serverFilter === '__global__' && !itemServer)
                        || itemServer === serverFilter;
                    return matchesSearch && matchesStock && matchesServer;
                });

                visibleItems.sort((a, b) => {
                    if (sortMode === 'points-asc') return Number(a.points || 0) - Number(b.points || 0);
                    if (sortMode === 'points-desc') return Number(b.points || 0) - Number(a.points || 0);
                    if (sortMode === 'stock-asc') {
                        const stockA = a.stock === null || a.stock === undefined || a.stock === '' ? Number.MAX_SAFE_INTEGER : Number(a.stock);
                        const stockB = b.stock === null || b.stock === undefined || b.stock === '' ? Number.MAX_SAFE_INTEGER : Number(b.stock);
                        return stockA - stockB;
                    }
                    if (sortMode === 'name') return String(a.name || '').localeCompare(String(b.name || ''), 'zh-CN');
                    return 0;
                });

                updateShopRefreshMeta(visibleItems.length);
                if (visibleItems.length === 0) {
                    const empty = document.createElement('div');
                    empty.className = 'shop-empty-state';
                    safeSetText(empty, sourceItems.length ? '没有符合条件的商品' : '商城暂时没有商品');
                    grid.appendChild(empty);
                    return;
                }

                visibleItems.forEach(item => {
                    const card = document.createElement('div');
                    card.className = 'shop-item-card';

                    const imageWrap = document.createElement('div');
                    imageWrap.className = 'item-image';

                    const img = document.createElement('img');
                    img.src = safeImageSrc(item.image);
                    img.alt = item?.name ? String(item.name) : '';
                    img.referrerPolicy = 'no-referrer';
                    setImageFallback(img);
                    imageWrap.appendChild(img);

                    const details = document.createElement('div');
                    details.className = 'item-details';

                    const name = document.createElement('h3');
                    name.className = 'item-name';
                    safeSetText(name, item.name);

                    const idp = document.createElement('p');
                    idp.className = 'item-id';
                    safeSetText(idp, `ID: ${item.itemId || ''}`);

                    const desc = document.createElement('p');
                    desc.className = 'item-description';
                    safeSetText(desc, item.description || '暂无描述');

                    const meta = document.createElement('div');
                    meta.className = 'item-meta';

                    const pts = document.createElement('span');
                    pts.className = 'item-points';
                    safeSetText(pts, `${item.points} 积分`);

                    const amt = document.createElement('span');
                    amt.className = 'item-stock';
                    const amountVal = Number.isFinite(parseInt(item.amount, 10)) ? parseInt(item.amount, 10) : 1;
                    safeSetText(amt, `数量: ${amountVal}`);

                    const st = document.createElement('span');
                    st.className = 'item-stock';
                    const unlimited = (item.stock === null || item.stock === undefined || item.stock === '');
                    safeSetText(st, `库存: ${unlimited ? '无限' : String(item.stock)}`);

                    const srvBadge = document.createElement('span');
                    srvBadge.className = 'item-stock item-server-badge';
                    safeSetText(srvBadge, `适用: ${formatServerScopeLabel(item.serverId)}`);

                    meta.appendChild(pts);
                    meta.appendChild(amt);
                    meta.appendChild(st);
                    meta.appendChild(srvBadge);

                    const actions = document.createElement('div');
                    actions.className = 'item-actions';

                    if (isAdmin) {
                        const editBtn = document.createElement('button');
                        editBtn.className = 'server-button small';
                        editBtn.type = 'button';
                        editBtn.title = '编辑商品';
                        editBtn.setAttribute('aria-label', '编辑商品');
                        appendIcon(editBtn, 'fas fa-edit', '编辑');
                        editBtn.addEventListener('click', () => openItemModal(item));

                        const delBtn = document.createElement('button');
                        delBtn.className = 'server-button danger small';
                        delBtn.type = 'button';
                        delBtn.title = '删除商品';
                        delBtn.setAttribute('aria-label', '删除商品');
                        appendIcon(delBtn, 'fas fa-trash', '删除');
                        delBtn.addEventListener('click', () => deleteItem(String(item.id)));

                        actions.appendChild(editBtn);
                        actions.appendChild(delBtn);
                    }

                    details.appendChild(name);
                    details.appendChild(idp);
                    details.appendChild(desc);
                    details.appendChild(meta);
                    details.appendChild(actions);

                    card.appendChild(imageWrap);
                    card.appendChild(details);
                    grid.appendChild(card);
                });
            }

            function getCouponStatus(coupon) {
                const expired = coupon?.expiresAt && new Date(coupon.expiresAt).getTime() < Date.now();
                if (expired) return { key: 'expired', text: '已过期', className: 'is-expired' };
                if (coupon?.oneTimeUse) {
                    return coupon.used
                        ? { key: 'used', text: '已使用', className: 'is-used' }
                        : { key: 'available', text: '未使用', className: 'is-available' };
                }
                const usedCount = Array.isArray(coupon?.usedBy) ? coupon.usedBy.length : 0;
                return usedCount > 0
                    ? { key: 'used', text: `已使用 (${usedCount}次)`, className: 'is-used' }
                    : { key: 'available', text: '未使用', className: 'is-available' };
            }

            function applyCouponFilters() {
                renderCoupons(latestShopCoupons);
            }

            function renderCoupons(coupons = latestShopCoupons) {
                const tbody = document.getElementById('coupons-body');
                if (!tbody) return;
                tbody.innerHTML = '';

                const search = String(document.getElementById('coupon-search')?.value || '').trim().toLowerCase();
                const statusFilter = document.getElementById('coupon-status-filter')?.value || 'all';
                const serverFilter = document.getElementById('coupon-server-filter')?.value || 'all';
                const sourceCoupons = Array.isArray(coupons) ? coupons : [];
                const visibleCoupons = sourceCoupons.filter(coupon => {
                    const status = getCouponStatus(coupon);
                    const itemText = (coupon.items || []).map(item => getMinecraftItemLabel(item.itemId)).join(' ');
                    const playerText = coupon.designatedPlayer || '未指定';
                    const serverText = formatServerScopeLabel(coupon.serverId);
                    const searchable = `${coupon.code || ''} ${itemText} ${playerText} ${serverText}`.toLowerCase();
                    const couponServer = String(coupon.serverId || '').trim();
                    const matchesServer = serverFilter === 'all'
                        || (serverFilter === '__global__' && !couponServer)
                        || couponServer === serverFilter;
                    return (!search || searchable.includes(search))
                        && (statusFilter === 'all' || status.key === statusFilter)
                        && matchesServer;
                });

                const countNode = document.getElementById('coupon-visible-count');
                if (countNode) {
                    countNode.textContent = visibleCoupons.length === sourceCoupons.length
                        ? `${sourceCoupons.length} 条记录`
                        : `显示 ${visibleCoupons.length} / ${sourceCoupons.length} 条`;
                }

                visibleCoupons.forEach(coupon => {
                    const status = getCouponStatus(coupon);
                    const playerUsed = coupon.designatedPlayer ? coupon.designatedPlayer : '未指定';
                    const itemInfo = (coupon.items || []).map(item => {
                        const label = getMinecraftItemLabel(item.itemId) || String(item.itemId || '');
                        return `${label} x${item.amount || 1}`;
                    }).join(', ');
                    const row = document.createElement('tr');

                    const tdCode = document.createElement('td');
                    safeSetText(tdCode, coupon.code);

                    const tdItems = document.createElement('td');
                    safeSetText(tdItems, itemInfo);

                    const tdServer = document.createElement('td');
                    safeSetText(tdServer, formatServerScopeLabel(coupon.serverId));

                    const tdPlayer = document.createElement('td');
                    safeSetText(tdPlayer, playerUsed);

                    const tdExp = document.createElement('td');
                    try {
                        safeSetText(tdExp, new Date(coupon.expiresAt).toLocaleDateString());
                    } catch (_) {
                        safeSetText(tdExp, '');
                    }

                    const tdStatus = document.createElement('td');
                    const statusBadge = document.createElement('span');
                    statusBadge.className = `coupon-status ${status.className}`;
                    safeSetText(statusBadge, status.text);
                    tdStatus.appendChild(statusBadge);

                    const tdAct = document.createElement('td');
                    const actionWrap = document.createElement('div');
                    actionWrap.className = 'coupon-actions';

                    const copyBtn = document.createElement('button');
                    copyBtn.className = 'server-button small';
                    copyBtn.type = 'button';
                    copyBtn.title = '复制兑换码';
                    copyBtn.setAttribute('aria-label', '复制兑换码');
                    appendIcon(copyBtn, 'fas fa-copy', '复制');
                    copyBtn.addEventListener('click', async () => {
                        try {
                            await copyText(String(coupon.code || ''));
                            showNotification('兑换码已复制');
                        } catch (_) {
                            showNotification('复制失败，请手动复制', 'error');
                        }
                    });

                    const deleteBtn = document.createElement('button');
                    deleteBtn.className = 'server-button danger small';
                    deleteBtn.type = 'button';
                    deleteBtn.title = '删除兑换码';
                    deleteBtn.setAttribute('aria-label', '删除兑换码');
                    appendIcon(deleteBtn, 'fas fa-trash', '删除');
                    deleteBtn.addEventListener('click', () => deleteCoupon(String(coupon.code)));

                    actionWrap.appendChild(copyBtn);
                    actionWrap.appendChild(deleteBtn);
                    tdAct.appendChild(actionWrap);

                    row.appendChild(tdCode);
                    row.appendChild(tdItems);
                    row.appendChild(tdServer);
                    row.appendChild(tdPlayer);
                    row.appendChild(tdExp);
                    row.appendChild(tdStatus);
                    row.appendChild(tdAct);

                    tbody.appendChild(row);
                });
            }
            // 打开兑换码生成弹窗

            function getDateInputValue(daysFromToday = 0) {
                const date = new Date();
                date.setHours(12, 0, 0, 0);
                date.setDate(date.getDate() + daysFromToday);
                const year = date.getFullYear();
                const month = String(date.getMonth() + 1).padStart(2, '0');
                const day = String(date.getDate()).padStart(2, '0');
                return `${year}-${month}-${day}`;
            }

            function openCouponModal() {
                if (!getAdminSession()) {
                    showNotification('管理员会话已过期，请重新登录', 'error');
                    return;
                }

                document.getElementById('coupon-type').value = 'item';
                document.getElementById('coupon-expires').min = getDateInputValue(0);
                document.getElementById('coupon-expires').value = getDateInputValue(3);
                document.getElementById('coupon-designated').value = '';
                document.getElementById('coupon-one-time').value = 'true';
                const couponServerSelect = document.getElementById('coupon-server-id');
                setAdminModalServerValue(couponServerSelect, '');
                ensureAdminServersLoaded();
                document.getElementById('coupon-item-id').value = '';
                document.getElementById('coupon-item-amount').value = 1;
                loadMinecraftItems();
                attachMinecraftItemPicker(document.getElementById('coupon-item-id'));

                const bundleContainer = document.getElementById('bundle-items-container');
                if (bundleContainer) {
                    bundleContainer.innerHTML = '';
                    bundleContainer.appendChild(createBundleItemRow());
                }
                toggleCouponType();
                openDialog('generate-coupon-modal', '#coupon-item-id');
            }

            // 关闭兑换码生成弹窗
            function closeGenerateCouponModal() {
                closeMinecraftItemPicker();
                closeDialog('generate-coupon-modal');
            }

            // 关闭兑换码显示弹窗
            function closeCouponModal() {
                closeDialog('coupon-modal');
            }
            // 切换兑换码类型显示
            function toggleCouponType() {
                const type = document.getElementById('coupon-type').value;
                const itemGroup = document.getElementById('coupon-item-group');
                const bundleGroup = document.getElementById('coupon-bundle-group');

                // 重置所有组
                itemGroup.style.display = 'none';
                bundleGroup.style.display = 'none';

                // 根据类型显示对应组
                if (type === 'item') {
                    itemGroup.style.display = 'grid';
                } else if (type === 'bundle') {
                    bundleGroup.style.display = 'grid';
                }
            }
            // 修复前端生成兑换码函数
            async function generateCoupon() {
                const type = document.getElementById('coupon-type').value;
                const expires = document.getElementById('coupon-expires').value;
                const designatedPlayer = document.getElementById('coupon-designated').value || '';
                const oneTimeUse = document.getElementById('coupon-one-time').value === 'true';
                const serverId = String(document.getElementById('coupon-server-id')?.value || '').trim();

                let items = [];

                if (type === 'item') {
                    const itemId = normalizeCouponItemId(document.getElementById('coupon-item-id').value);
                    const amount = normalizeCouponAmount(document.getElementById('coupon-item-amount').value);
                    if (!itemId) {
                        showNotification('请输入有效的MC物品ID', 'error');
                        return;
                    }
                    if (amount === null) {
                        showNotification(`物品数量需在 1-${window.__couponItemMaxAmount || 2304} 之间`, 'error');
                        return;
                    }
                    items.push({ itemId, amount });
                } else if (type === 'bundle') {
                    const itemElements = document.querySelectorAll('#bundle-items-container .bundle-item');
                    let hasInvalidBundleItem = false;
                    itemElements.forEach(item => {
                        const rawItemId = String(item.querySelector('.bundle-item-id').value || '').trim();
                        const itemId = normalizeCouponItemId(rawItemId);
                        const amount = normalizeCouponAmount(item.querySelector('.bundle-item-amount').value);
                        if (!rawItemId) return;
                        if (!itemId || amount === null) {
                            hasInvalidBundleItem = true;
                            return;
                        }
                        items.push({ itemId, amount });
                    });

                    if (hasInvalidBundleItem) {
                        showNotification(`礼包内有不合法的MC物品ID或数量（1-${window.__couponItemMaxAmount || 2304}）`, 'error');
                        return;
                    }

                    if (items.length === 0) {
                        showNotification('请添加至少一个有效的MC物品到礼包', 'error');
                        return;
                    }
                }

                if (!expires) {
                    showNotification('请选择过期时间', 'error');
                    return;
                }

                try {
                    showLoading(true);
                    const session = localStorage.getItem('adminSession');
                    if (!session) {
                        showNotification('管理员会话已过期，请重新登录', 'error');
                        return;
                    }

                    const response = await fetch(apiUrl({ method: 'generateCoupon' }), {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({
                            type, items, designatedPlayer, expiresAt: expires, oneTimeUse, serverId
                        })
                    });

                    const data = await response.json();
                    if (data.success) {
                        showNotification(`兑换码生成成功: ${data.couponCode}`);
                        closeGenerateCouponModal();

                        // 显示兑换码弹窗
                        document.getElementById('coupon-item-name').textContent =
                            type === 'item' ? `${getMinecraftItemLabel(items[0].itemId)} x ${items[0].amount}` :
                                `礼包 (${items.length} 个物品)`;
                        document.getElementById('coupon-code').textContent = data.couponCode;
                        document.getElementById('coupon-expiry-date').textContent =
                            new Date(`${expires}T00:00:00`).toLocaleDateString();
                        openDialog('coupon-modal');

                        // 刷新兑换码列表
                        await refreshShop({ silent: true });
                        loadMinecraftItems({ force: true });
                    } else {
                        showNotification(data.message, 'error');
                    }
                } catch (error) {
                    console.error('生成兑换码失败:', error);
                    showNotification('生成兑换码失败', 'error');
                } finally {
                    showLoading(false);
                }
            }
            // 删除兑换码
            async function deleteCoupon(code) {
                const ok = await window.confirmAdminAction({
                    title: '确认删除兑换码',
                    message: `确定要删除兑换码 ${code} 吗？删除后将无法再被兑换。`,
                    confirmText: '确认删除',
                    tone: 'danger'
                });
                if (!ok) return;

                try {
                    showLoading(true);
                    // 获取管理员会话
                    const session = localStorage.getItem('adminSession');
                    // 添加session参数到请求
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': session },
                        body: JSON.stringify({ method: 'deleteCoupon', code })
                    });
                    const data = await response.json();

                    if (data.success) {
                        showNotification('兑换码已删除');
                        await refreshShop({ silent: true });
                    } else {
                        showNotification(data.message, 'error');
                    }
                } catch (error) {
                    console.error('删除兑换码失败:', error);
                    showNotification('删除失败', 'error');
                } finally {
                    showLoading(false);
                }
            }
            document.getElementById('save-item-btn').addEventListener('click', saveShopItem);
            document.getElementById('item-image-upload')?.addEventListener('change', function (event) {
                const file = event.target.files && event.target.files[0];
                itemImageUploadPromise = uploadItemImage(file).finally(() => {
                    this.value = '';
                    itemImageUploadPromise = null;
                });
            });
            document.addEventListener('change', event => {
                const input = event.target?.closest?.('.bundle-item-id');
                if (!input) return;
                const normalized = normalizeCouponItemId(input.value);
                if (normalized) input.value = normalized;
            });
            // 更新validateInput函数
            
            // 在脚本部分添加密码修改功能
            

            // 清空密码字段
            
            // 每日0点自动刷新签到状态
            
            // 初始化页面
            function initPage() {
    document.querySelectorAll('.nav-item[onclick]').forEach(item => {
        if (!item.hasAttribute('role')) item.setAttribute('role', 'button');
        if (!item.hasAttribute('tabindex')) item.setAttribute('tabindex', '0');
        item.addEventListener('keydown', event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); item.click(); } });
    });
}
            // 监听ESC键关闭弹窗
            
            // 密码显示/隐藏切换
            

            // 切换管理员登录模式
            
            function setAdminTOTPError(text) {
    const errorEl = document.getElementById('admin-totp-error');
    if (!errorEl) return;
    const t = msg => (window.GBCI18N?.t ? window.GBCI18N.t(msg) : msg);
    errorEl.textContent = text ? t(text) : '';
}

            function openAdminTOTPModal() {
    const input = document.getElementById('login-totp');
    if (input) input.value = '';
    setAdminTOTPError('');
    openDialog('admin-totp-modal', '#login-totp');
}

            function closeAdminTOTPModal() {
    const input = document.getElementById('login-totp');
    if (input) input.value = '';
    setAdminTOTPError('');
    closeDialog('admin-totp-modal');
}

            async function completeAdminLogin(username, result) {
    closeAdminTOTPModal();
    const passwordInput = document.getElementById('login-password');
    if (passwordInput) passwordInput.value = '';
    localStorage.setItem('adminSession', result.session);
    isAdmin = true;
    isLoggedIn = true;
    userData.username = username;
    document.body.classList.add('admin-session');
    document.getElementById('login-page').style.display = 'none';
    document.getElementById('main-system').style.display = 'grid';
    document.getElementById('username-display').textContent = username;
    document.getElementById('user-status').textContent = '管理员';
    document.getElementById('user-center-kicker').textContent = 'ADMIN DIRECTORY';
    document.getElementById('user-center-title').textContent = '账户列表';
    document.getElementById('user-center-description').textContent = '查看账户状态并管理用户';
    document.getElementById('admin-user-management').style.display = 'block';
    document.querySelectorAll('.admin-only').forEach(element => { element.style.display = ''; });
    await loadAdminUserData();
    ensureAdminServersLoaded();
    switchPage('user-center');
    showNotification('管理员登录成功');
}

            // 密码显示/隐藏切换
            function togglePasswordVisibility(button) {
                const input = document.getElementById('login-password');
                const icon = button?.querySelector('i');
                if (!input || !icon) return;
                const show = input.type === 'password';
                input.type = show ? 'text' : 'password';
                icon.className = show ? 'fas fa-eye-slash' : 'fas fa-eye';
                const label = show ? '隐藏密码' : '显示密码';
                button.setAttribute('aria-label', window.GBCI18N?.t ? window.GBCI18N.t(label) : label);
            }

            // 登录功能（两步验证：先验证账号密码，启用 TOTP 时再单独弹出验证码弹窗）
            async function login() {
    const username = document.getElementById('login-username')?.value.trim() || '';
    const password = document.getElementById('login-password')?.value || '';
    const button = document.getElementById('admin-login-button');
    if (!username || !password) { showNotification('请填写管理员账户和密码', 'error'); return; }
    button.disabled = true;
    showLoading(true);
    try {
        const response = await fetch('/api/adminLogin', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: username, passwd: password }) });
        const result = await response.json();
        if (response.ok && result.totpRequired) {
            openAdminTOTPModal();
            return;
        }
        if (!response.ok || !result.success || !result.session) throw new Error(result.message || '管理员登录失败');
        await completeAdminLogin(username, result);
    } catch (error) {
        showNotification(error.message || '管理员登录失败', 'error');
    } finally {
        button.disabled = false;
        showLoading(false);
    }
}

            async function submitAdminTOTPLogin(event) {
    if (event) event.preventDefault();
    const username = document.getElementById('login-username')?.value.trim() || '';
    const password = document.getElementById('login-password')?.value || '';
    const input = document.getElementById('login-totp');
    const totp = (input?.value || '').replace(/\s+/g, '');
    const submitBtn = document.getElementById('admin-totp-submit');
    if (!username || !password) {
        closeAdminTOTPModal();
        showNotification('请填写管理员账户和密码', 'error');
        return;
    }
    if (!totp) {
        setAdminTOTPError('请输入 TOTP 验证码');
        input?.focus();
        return;
    }
    setAdminTOTPError('');
    if (submitBtn) submitBtn.disabled = true;
    showLoading(true);
    try {
        const response = await fetch('/api/adminLogin', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: username, passwd: password, totp }) });
        const result = await response.json();
        if (!response.ok || !result.success || !result.session) {
            const message = result.message || 'TOTP验证码错误';
            setAdminTOTPError(message);
            if (response.status === 429) {
                showNotification(message, 'error');
            }
            if (input) {
                input.value = '';
                input.focus();
            }
            return;
        }
        await completeAdminLogin(username, result);
    } catch (error) {
        setAdminTOTPError(error.message || '管理员登录失败');
        input?.focus();
    } finally {
        if (submitBtn) submitBtn.disabled = false;
        showLoading(false);
    }
}

['login-username', 'login-password'].forEach(id => {
    document.getElementById(id)?.addEventListener('keydown', event => {
        if (event.key === 'Enter') {
            event.preventDefault();
            login();
        }
    });
});

document.addEventListener('keydown', event => {
    if (event.key === 'Escape') {
        const totpModal = document.getElementById('admin-totp-modal');
        if (totpModal && totpModal.getAttribute('aria-hidden') === 'false') {
            event.preventDefault();
            closeAdminTOTPModal();
        }
    }
});

            // 打开注册/忘记密码弹窗
            

            // 关闭弹窗
            

            // 切换认证标签页
            

            

            // 注册功能（添加防重复点击）
            

            // 验证注册
            

            // 忘记密码功能（添加防重复点击）
            

            // 验证密码重置
            

            // 开始验证码倒计时
            
            

            

            // 修改：服务器登录功能 - 立即更新状态
            

            // 修改：服务器登出功能 - 立即更新状态
            
            // 修改 fetchUserInfo 函数
            

            

            async function refreshUserCenter() {
                const button = document.getElementById('user-center-refresh');
                if (button) button.disabled = true;
                try {
                    if (isAdmin) {
                        await loadAdminUserData();
                    } else {
                        await fetchUserInfo();
                    }
                    showNotification('用户中心已刷新');
                } catch (error) {
                    console.error('刷新用户中心失败:', error);
                    showNotification('刷新用户中心失败', 'error');
                } finally {
                    if (button) button.disabled = false;
                }
            }

            function openCreateUserModal() {
                const form = document.getElementById('create-user-form');
                const status = document.getElementById('create-user-status');
                form?.reset();
                if (status) status.textContent = '';
                openDialog('create-user-modal', '#create-user-name');
            }

            function closeCreateUserModal() {
                closeDialog('create-user-modal');
            }

            async function createAdminUser(event) {
                event.preventDefault();
                const form = document.getElementById('create-user-form');
                const status = document.getElementById('create-user-status');
                const button = document.getElementById('create-user-submit');
                const session = getAdminSession();
                if (!session) {
                    if (status) status.textContent = '管理员会话已过期，请重新登录';
                    return;
                }

                button.disabled = true;
                if (status) status.textContent = '';
                try {
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({
                            method: 'createUser',
                            name: document.getElementById('create-user-name').value.trim(),
                            email: document.getElementById('create-user-email').value.trim(),
                            passwd: document.getElementById('create-user-password').value
                        })
                    });
                    const result = await response.json();
                    if (!response.ok || !result.success) throw new Error(result.message || '创建用户失败');

                    closeCreateUserModal();
                    form.reset();
                    await loadAdminUserData();
                    showNotification('用户已创建并激活');
                } catch (error) {
                    if (status) status.textContent = error.message || '创建用户失败';
                } finally {
                    button.disabled = false;
                }
            }
            // 修改：状态更新函数 - 确保UI立即刷新
            
            // 修改：格式化时间显示 - 更精确
            function formatTime(ms) {
                if (!ms) return "0分钟";

                const seconds = Math.floor(ms / 1000);
                const minutes = Math.floor(seconds / 60);
                const hours = Math.floor(minutes / 60);
                const days = Math.floor(hours / 24);

                // 处理超大时间值
                if (days > 365) {
                    const years = Math.floor(days / 365);
                    const remainingDays = days % 365;
                    return `${years}年${remainingDays}天`;
                }

                if (days > 0) {
                    const remainingHours = hours % 24;
                    return `${days}天${remainingHours}小时`;
                }
                if (hours > 0) {
                    const remainingMinutes = minutes % 60;
                    return `${hours}小时${remainingMinutes}分钟`;
                }
                if (minutes > 0) {
                    return `${minutes}分钟`;
                }
                return `${seconds}秒`;
            }
            // 修改refreshPoints函数，从排行榜获取最新积分
            
            // 服务器状态检测统一由后端 /api/serverStatus 发起，前端只展示后端结果。

            

            // 修改前端服务器状态刷新函数
            

            function renderEmailDisplay(username, email, target = null) {
                const emailSpan = target || getEmailSpan(username);
                if (!emailSpan) return;

                emailSpan.dataset.email = email || '';
                emailSpan.textContent = '';

                const value = document.createElement('span');
                value.className = 'email-text';
                safeSetText(value, email || '');

                const editBtn = document.createElement('button');
                editBtn.type = 'button';
                editBtn.className = 'server-button primary small';
                editBtn.title = '编辑邮箱';
                editBtn.setAttribute('aria-label', '编辑邮箱');
                appendIcon(editBtn, 'fas fa-edit');
                editBtn.addEventListener('click', () => showEditEmail(username));

                emailSpan.appendChild(value);
                emailSpan.appendChild(document.createTextNode(' '));
                emailSpan.appendChild(editBtn);
            }

            // 加载管理员用户数据
            async function loadAdminUserData() {
                try {
                    showLoading(true);
                    const session = localStorage.getItem('adminSession');
                    // 调用获取所有用户API
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', 'X-Admin-Session': session },
                        body: JSON.stringify({ method: 'getAllUsers' })
                    });
                    const data = await response.json();

                    if (!data.success) {
                        showNotification('获取用户数据失败: ' + data.message, 'error');
                        return;
                    }

                    const users = data.users;
                    const tableBody = document.getElementById('user-table-body');
                    tableBody.innerHTML = '';

                    const statusCounts = users.reduce((counts, user) => {
                        if (Object.prototype.hasOwnProperty.call(counts, user.status)) {
                            counts[user.status] += 1;
                        }
                        return counts;
                    }, { active: 0, inactive: 0, banned: 0 });
                    document.getElementById('admin-user-total').textContent = users.length;
                    document.getElementById('admin-user-active').textContent = statusCounts.active;
                    document.getElementById('admin-user-inactive').textContent = statusCounts.inactive;
                    document.getElementById('admin-user-banned').textContent = statusCounts.banned;

                    if (users.length === 0) {
                        const row = document.createElement('tr');
                        const cell = document.createElement('td');
                        cell.className = 'table-empty-state';
                        cell.colSpan = 7;
                        cell.textContent = '暂无用户';
                        row.appendChild(cell);
                        tableBody.appendChild(row);
                    }

                    users.forEach(user => {
                        const row = document.createElement('tr');

                        let statusClass = '';
                        let statusText = '';

                        switch (user.status) {
                            case 'active':
                                statusClass = 'status-active';
                                statusText = '已激活';
                                break;
                            case 'inactive':
                                statusClass = 'status-inactive';
                                statusText = '未激活';
                                break;
                            case 'banned':
                                statusClass = 'status-banned';
                                statusText = '已封禁';
                                break;
                        }

                        // 安全：避免 innerHTML 拼接用户可控字段，防止DOM XSS
                        const nameCell = document.createElement('td');
                        nameCell.className = 'dynamic-value';
                        nameCell.textContent = user.name;
                        row.appendChild(nameCell);

                        const emailCell = document.createElement('td');
                        const emailSpan = document.createElement('span');
                        emailSpan.id = emailNodeId(user.name);
                        renderEmailDisplay(user.name, user.email || '', emailSpan);
                        emailCell.appendChild(emailSpan);
                        row.appendChild(emailCell);

                        const statusCell = document.createElement('td');
                        statusCell.className = statusClass;
                        statusCell.textContent = statusText;
                        row.appendChild(statusCell);

                        const joinCell = document.createElement('td');
                        joinCell.textContent = user.joinDate || '未知';
                        row.appendChild(joinCell);

                        const lastLoginCell = document.createElement('td');
                        lastLoginCell.textContent = user.lastLogin || '从未登录';
                        row.appendChild(lastLoginCell);

                        const onlineCell = document.createElement('td');
                        onlineCell.textContent = formatTime(user.onlineTime || 0);
                        row.appendChild(onlineCell);

                        const actionsCell = document.createElement('td');
                        const actionsDiv = document.createElement('div');
                        actionsDiv.className = 'action-buttons';

                        const activateBtn = document.createElement('button');
                        activateBtn.type = 'button';
                        activateBtn.className = `server-button success ${user.status !== 'active' ? '' : 'disabled'}`.trim();
                        activateBtn.textContent = '激活';
                        activateBtn.disabled = user.status === 'active';
                        activateBtn.addEventListener('click', () => adminAction('activate', user.name));
                        actionsDiv.appendChild(activateBtn);

                        const banBtn = document.createElement('button');
                        banBtn.type = 'button';
                        banBtn.className = `server-button warning ${user.status !== 'banned' ? '' : 'disabled'}`.trim();
                        banBtn.textContent = '封禁';
                        banBtn.disabled = user.status === 'banned';
                        banBtn.addEventListener('click', () => adminAction('ban', user.name));
                        actionsDiv.appendChild(banBtn);

                        const unbanBtn = document.createElement('button');
                        unbanBtn.type = 'button';
                        unbanBtn.className = `server-button primary ${user.status === 'banned' ? '' : 'disabled'}`.trim();
                        unbanBtn.textContent = '解封';
                        unbanBtn.disabled = user.status !== 'banned';
                        unbanBtn.addEventListener('click', () => adminAction('unban', user.name));
                        actionsDiv.appendChild(unbanBtn);

                        const deleteBtn = document.createElement('button');
                        deleteBtn.className = 'server-button danger';
                        deleteBtn.type = 'button';
                        deleteBtn.title = '删除用户';
                        deleteBtn.setAttribute('aria-label', '删除用户');
                        appendIcon(deleteBtn, 'fas fa-trash-alt');
                        deleteBtn.addEventListener('click', () => deleteUser(user.name));
                        actionsDiv.appendChild(deleteBtn);

                        actionsCell.appendChild(actionsDiv);
                        row.appendChild(actionsCell);

                        tableBody.appendChild(row);
                    });

                } catch (error) {
                    console.error('加载用户数据错误:', error);
                    showNotification('加载用户数据失败', 'error');
                } finally {
                    showLoading(false);
                }
            }

            // 管理员操作
            async function adminAction(action, username) {
                let actionText = '';
                let method = '';

                switch (action) {
                    case 'activate':
                        actionText = '激活';
                        method = 'activateUser';
                        break;
                    case 'ban':
                        actionText = '封禁';
                        method = 'banUser';
                        break;
                    case 'unban':
                        actionText = '解封';
                        method = 'unbanUser';
                        break;
                }

                const isBan = action === 'ban';
                const ok = await window.confirmAdminAction({
                    title: isBan ? '确认封禁用户' : '确认解封用户',
                    message: isBan
                        ? `确定要封禁用户 ${username} 吗？封禁后该玩家将无法登录网页与服务器。`
                        : `确定要解封用户 ${username} 吗？`,
                    confirmText: isBan ? '确认封禁' : '确认解封',
                    tone: isBan ? 'warning' : 'primary'
                });
                if (!ok) {
                    return;
                }

                try {
                    showLoading(true);
                    const session = localStorage.getItem('adminSession');
                    if (!session) {
                        showNotification('管理员会话已过期，请重新登录', 'error');
                        return;
                    }
                    // 调用管理员操作API
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({ method, name: username })
                    });
                    const data = await response.json();

                    if (data.success) {
                        showNotification(isBan ? `用户 ${username} 已封禁` : `用户 ${username} 已解封`);
                        loadAdminUserData();
                    } else {
                        showNotification(isBan ? `封禁用户失败: ${data.message}` : `解封用户失败: ${data.message}`, 'error');
                    }
                } catch (error) {
                    console.error(`${actionText}用户错误:`, error);
                    showNotification(`${actionText}用户失败`, 'error');
                } finally {
                    showLoading(false);
                }
            }
            // 添加删除用户函数
            async function deleteUser(username) {
                const ok = await window.confirmAdminAction({
                    title: '永久删除用户',
                    message: `确定要永久删除用户 ${username} 吗？该用户的账户、签到与积分数据将被彻底移除且无法恢复。`,
                    confirmText: '永久删除',
                    tone: 'danger',
                    requireAck: true,
                    ackText: '我已了解此操作不可撤销，确认永久删除该用户'
                });
                if (!ok) {
                    return;
                }

                try {
                    showLoading(true);
                    const session = localStorage.getItem('adminSession');
                    if (!session) {
                        showNotification('管理员会话已过期，请重新登录', 'error');
                        return;
                    }
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({ method: 'deleteUser', name: username })
                    });
                    const data = await response.json();

                    if (data.success) {
                        showNotification(`用户 ${username} 已永久删除`);
                        loadAdminUserData();
                    } else {
                        showNotification(`删除用户失败: ${data.message}`, 'error');
                    }
                } catch (error) {
                    console.error(`删除用户错误:`, error);
                    showNotification(`删除用户失败`, 'error');
                } finally {
                    showLoading(false);
                }
            }
            // 添加邮箱编辑相关函数
            function showEditEmail(username) {
                const emailSpan = getEmailSpan(username);
                if (!emailSpan) return;
                const currentEmail = emailSpan.dataset.email || '';

                // 创建编辑表单
                emailSpan.textContent = '';
                const wrap = document.createElement('span');
                wrap.className = 'email-edit';

                const input = document.createElement('input');
                input.type = 'email';
                input.className = 'email-edit-input';
                input.id = `edit-${emailNodeId(username)}`;
                input.value = currentEmail;

                const saveBtn = document.createElement('button');
                saveBtn.type = 'button';
                saveBtn.className = 'server-button success small';
                saveBtn.title = '保存邮箱';
                saveBtn.setAttribute('aria-label', '保存邮箱');
                appendIcon(saveBtn, 'fas fa-check');
                saveBtn.addEventListener('click', () => saveEmail(username));

                const cancelBtn = document.createElement('button');
                cancelBtn.type = 'button';
                cancelBtn.className = 'server-button small';
                cancelBtn.title = '取消编辑';
                cancelBtn.setAttribute('aria-label', '取消编辑');
                appendIcon(cancelBtn, 'fas fa-times');
                cancelBtn.addEventListener('click', () => cancelEditEmail(username, currentEmail));

                wrap.appendChild(input);
                wrap.appendChild(saveBtn);
                wrap.appendChild(cancelBtn);
                emailSpan.appendChild(wrap);
                input.focus();
            }

            function cancelEditEmail(username, originalEmail) {
                renderEmailDisplay(username, originalEmail);
            }

            async function saveEmail(username) {
                const emailSpan = getEmailSpan(username);
                const input = emailSpan ? emailSpan.querySelector('.email-edit-input') : null;
                const newEmail = input ? input.value.trim() : '';
                if (!newEmail) {
                    showNotification("邮箱不能为空", "error");
                    return;
                }

                try {
                    showLoading(true);
                    const session = localStorage.getItem('adminSession');
                    if (!session) {
                        showNotification('管理员会话已过期，请重新登录', 'error');
                        return;
                    }
                    const response = await fetch(API_BASE_URL, {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'X-Admin-Session': session
                        },
                        body: JSON.stringify({
                            method: 'updateEmail',
                            name: username,
                            newEmail
                        })
                    });
                    const data = await response.json();

                    if (data.success) {
                        showNotification("邮箱更新成功");
                        // 更新显示
                        renderEmailDisplay(username, newEmail);
                    } else {
                        showNotification(`邮箱更新失败: ${data.message}`, "error");
                        if (input) input.focus();
                    }
                } catch (error) {
                    console.error("保存邮箱错误:", error);
                    showNotification("保存邮箱失败", "error");
                } finally {
                    showLoading(false);
                }
            }
            

            

            

            // 以服务端返回的日期为锚点生成本周日历。
            
            // 更新签到按钮状态
            
            // 获取用户签到数据
            
            // 修改点3：修改排行榜刷新函数，存储最新数据
            

            // 新增函数：渲染排行榜
            
            // 修改点4：添加账户设置刷新功能
            
            // 修改签到函数
            
            const ADMIN_CONFIG_TAB_META = {
                'admin-announcements': {
                    title: '公告管理',
                    kicker: 'Announcements',
                    heading: '玩家端公告管理',
                    desc: '集中配置多条玩家端弹出式公告、显示范围、置顶顺序与定时生效窗口，保存后即刻生效。',
                    showServiceActions: false
                },
                'admin-mail': {
                    title: '邮件服务',
                    kicker: 'Mail Service',
                    heading: 'SMTP 邮件服务',
                    desc: '配置注册验证与密码找回发信通道，支持在线发送测试邮件。',
                    showServiceActions: false
                },
                'admin-monitor': {
                    title: '状态与告警',
                    kicker: 'Monitoring & Alerts',
                    heading: '服务器状态与告警',
                    desc: '配置多子服或独立 MC 服务器状态探测与 Webhook 离线/恢复告警通知。',
                    showServiceActions: false
                },
                'admin-security': {
                    title: '安全中心',
                    kicker: 'Security Center',
                    heading: '安全防护与访问控制',
                    desc: '集中管理登录防爆破、验证码限流、IP 黑白名单、公网插件入口与实时锁定解锁。',
                    showServiceActions: false
                },
                'admin-maintenance': {
                    title: '备份与运维',
                    kicker: 'Backup & Maintenance',
                    heading: '版本更新、数据备份与日志',
                    desc: '在线检查版本更新、执行完整数据备份导入导出与运行日志自动清理策略。',
                    showServiceActions: true
                },
                'admin-config': {
                    title: '运行配置',
                    kicker: 'Runtime Config',
                    heading: '服务运行配置',
                    desc: '修改基础服务参数、积分商城与线路端口 Webhook、内网插件接口设置，点击保存配置后统一持久化。',
                    showServiceActions: true
                }
            };
            let adminConfigLoadedOnce = false;

            function syncAdminConfigTabView(page) {
                const meta = ADMIN_CONFIG_TAB_META[page];
                if (!meta) return;
                const panel = document.getElementById('admin-config-panel');
                if (panel) panel.classList.toggle('is-sub-config-tab', !meta.showServiceActions);
                const kickerEl = document.getElementById('admin-config-kicker');
                const headingEl = document.getElementById('admin-config-heading');
                const descEl = document.getElementById('admin-config-desc');
                if (kickerEl) kickerEl.textContent = meta.kicker;
                if (headingEl) headingEl.textContent = meta.heading;
                if (descEl) descEl.textContent = meta.desc;
                document.querySelectorAll('#admin-config fieldset[data-config-tab]').forEach(fs => {
                    fs.hidden = fs.dataset.configTab !== page;
                });
            }

            // 切换页面
            function switchPage(page) {
    const prevPage = currentPage;
    if (prevPage === 'shop' && page !== 'shop') stopShopAutoRefresh();
    const isConfigTab = Object.prototype.hasOwnProperty.call(ADMIN_CONFIG_TAB_META, page);
    const wasConfigTab = Object.prototype.hasOwnProperty.call(ADMIN_CONFIG_TAB_META, prevPage);
    if (!isConfigTab && !['user-center', 'shop', 'plugin-tokens'].includes(page)) page = 'user-center';
    currentPage = page;
    if (page === 'shop') { refreshShop(); startShopAutoRefresh(); }
    if (page === 'user-center') loadAdminUserData();
    if (isConfigTab) {
        syncAdminConfigTabView(page);
        if (!wasConfigTab || !adminConfigLoadedOnce) {
            adminConfigLoadedOnce = true;
            window.loadAdminConfig?.();
        }
    }
    if (page === 'plugin-tokens') window.loadPluginTokens?.();
    document.querySelectorAll('.nav-item').forEach(item => item.classList.toggle('active', item.dataset.page === page));
    document.getElementById('page-title').textContent = getPageTitle(page);
    const targetSectionId = isConfigTab ? 'admin-config' : page;
    document.querySelectorAll('.page-content').forEach(content => { content.style.display = content.id === targetSectionId ? 'block' : 'none'; });
}

            // 获取页面标题
            function getPageTitle(page) {
    if (ADMIN_CONFIG_TAB_META[page]) return ADMIN_CONFIG_TAB_META[page].title;
    return ({ 'user-center': '用户管理', shop: '积分商城', 'plugin-tokens': '插件与 API' })[page] || '管理控制台';
}

            // 退出登录
            function logout() {
    isLoggedIn = false;
    isAdmin = false;
    stopShopAutoRefresh();
    localStorage.removeItem('adminSession');
    document.body.classList.remove('admin-session');
    document.getElementById('main-system').style.display = 'none';
    document.getElementById('login-page').style.display = 'flex';
    location.reload();
}


            // 头像上传
            // 从后端读取限制，避免“前端允许但后端拒绝/或反之”的不一致
            window.__avatarMaxBytes = window.__avatarMaxBytes || (9 * 1024 * 1024); // 兜底值
            window.__itemImageMaxBytes = window.__itemImageMaxBytes || (5 * 1024 * 1024);
            window.__couponItemMaxAmount = window.__couponItemMaxAmount || 2304;
            (function syncPublicLimits() {
                fetch('/api/publicConfig', { method: 'POST', cache: 'no-store' })
                    .then(r => r.json())
                    .then(cfg => {
                        const avatarLimit = cfg && cfg.success && cfg.limits && cfg.limits.maxAvatarBytes;
                        const itemImageLimit = cfg && cfg.success && cfg.limits && cfg.limits.maxItemImageBytes;
                        const couponItemLimit = cfg && cfg.success && cfg.limits && cfg.limits.maxCouponItemAmount;
                        if (typeof avatarLimit === 'number' && avatarLimit > 0) window.__avatarMaxBytes = avatarLimit;
                        if (typeof itemImageLimit === 'number' && itemImageLimit > 0) window.__itemImageMaxBytes = itemImageLimit;
                        if (typeof couponItemLimit === 'number' && couponItemLimit > 0) window.__couponItemMaxAmount = couponItemLimit;
                    })
                    .catch(() => { /* ignore */ });
            })();

            

            // 初始化页面
            


            // 登录与导航的键盘操作；主题切换统一由 theme.js 处理。
            

        
window.addEventListener('load', () => { initPage(); document.body.classList.remove('loading'); });
