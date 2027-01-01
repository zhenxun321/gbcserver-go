package com.gbc.plugin.core;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URI;
import java.net.URL;
import java.net.URLEncoder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Iterator;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicLong;

/**
 * GBCPlugin 跨平台核心引擎（协议 v2）：
 * 统一封装白名单校验、入服确认、在线心跳、登出上报、握手就绪、物品库同步、/coupon 幂等兑换与掉线补发。
 */
public final class GBCEngine {
    public static final String PLUGIN_ID = "GBCPlugin";
    public static final int PLUGIN_PROTOCOL_VERSION = 2;
    public static final String WHITELIST_TAKEOVER_COMMAND_MESSAGE =
            "白名单已由 GBCPlugin 强制接管，请在 GBC 管理台或网页端管理；如需恢复原版白名单，请先将 config.yml 中 modules.whitelist.enabled 设为 false 并执行 /gbc reload。";

    private static final String HEADER_PLUGIN_NAME = "X-GBC-Plugin-Name";
    private static final String HEADER_PLUGIN_VERSION = "X-GBC-Plugin-Version";
    private static final String HEADER_PLUGIN_PROTOCOL = "X-GBC-Plugin-Protocol";
    private static final String HEADER_SERVER_PROTOCOL = "X-GBC-Server-Plugin-Protocol";
    private static final String HEADER_SERVER_MIN_PROTOCOL = "X-GBC-Server-Min-Plugin-Protocol";
    private static final String HEADER_UPGRADE_REQUIRED = "X-GBC-Plugin-Upgrade-Required";
    private static final String HEADER_UPGRADE_MESSAGE = "X-GBC-Plugin-Upgrade-Message";

    private static final int MAX_WHITELIST_RESPONSE_BYTES = 256 * 1024;
    private static final int MAX_COUPON_RESPONSE_BYTES = 64 * 1024;
    private static final int MAX_COUPON_AUTOMATIC_RETRIES = 3;
    private static final long UPGRADE_WARNING_COOLDOWN_MS = 30L * 60L * 1000L;
    private static final long PENDING_PRUNE_INTERVAL_MS = 30L * 1000L;

    private final GBCPlatform platform;
    private final Object stateLock = new Object();
    private final Map<UUID, PendingLogin> pendingLoginAttempts = new ConcurrentHashMap<>();
    private final Set<UUID> pendingCouponRequests = ConcurrentHashMap.newKeySet();
    private final Set<UUID> deliveringPlayers = ConcurrentHashMap.newKeySet();
    private final AtomicLong lastUpgradeWarningAt = new AtomicLong(0L);
    private final AtomicLong lastPendingPruneAt = new AtomicLong(0L);

    private volatile URI apiBase;
    private volatile String pluginToken = "";
    private volatile int requestTimeoutMillis = 3000;
    private volatile int connectTimeoutMillis = 2000;
    private volatile boolean whitelistEnabled = true;
    private volatile boolean couponEnabled = true;
    private volatile int maxItemAmount = 2304;
    private volatile int heartbeatIntervalSeconds = 30;
    private volatile boolean serverHandshaked = false;

    private volatile GBCDeliveryLedger ledger;
    private volatile Runnable cancelHeartbeatTask;
    private volatile boolean itemCatalogSynced = false;
    private final AtomicBoolean itemCatalogSyncInFlight = new AtomicBoolean(false);

    private static final class PendingLogin {
        final String playerName;
        final String attemptId;
        final long expiresAt;

        PendingLogin(String playerName, String attemptId, long expiresAt) {
            this.playerName = playerName;
            this.attemptId = attemptId;
            this.expiresAt = expiresAt;
        }
    }

    private static final class HttpResult {
        final int statusCode;
        final String body;

        HttpResult(int statusCode, String body) {
            this.statusCode = statusCode;
            this.body = body;
        }
    }

    public GBCEngine(GBCPlatform platform) {
        this.platform = platform;
    }

    public boolean isWhitelistEnabled() {
        return whitelistEnabled;
    }

    public boolean isCouponEnabled() {
        return couponEnabled;
    }

    public int getMaxItemAmount() {
        return maxItemAmount;
    }

    public int getHeartbeatIntervalSeconds() {
        return heartbeatIntervalSeconds;
    }

    public String start() {
        String configError = applyLoadedConfig(platform.loadConfig(), false);
        if (configError != null) {
            return configError;
        }
        enforceWhitelistTakeover("启动");
        restartBackgroundTasks();
        platform.logInfo("GBCPlugin v" + platform.getPluginVersion()
                + " (protocol " + PLUGIN_PROTOCOL_VERSION + ") 已启用"
                + " [whitelist=" + whitelistEnabled + ", coupon=" + couponEnabled + "]。");
        return null;
    }

    public void stop() {
        cancelHeartbeat();
        serverHandshaked = false;
        lastUpgradeWarningAt.set(0L);
        pendingLoginAttempts.clear();
        pendingCouponRequests.clear();
        deliveringPlayers.clear();
        platform.logInfo("GBCPlugin 已停用。");
    }

    public String reload() {
        String configError = applyLoadedConfig(platform.loadConfig(), true);
        if (configError != null) {
            platform.logWarning("执行 /gbc reload 失败（已保留旧配置）：" + configError);
            return "GBCPlugin reload failed (kept previous config): " + configError;
        }
        enforceWhitelistTakeover("重载");
        restartBackgroundTasks();
        platform.logInfo("已通过 /gbc reload 重载配置并重建后台任务。");
        return "GBCPlugin configuration reloaded [whitelist=" + whitelistEnabled
                + ", coupon=" + couponEnabled
                + ", heartbeat=" + heartbeatIntervalSeconds + "s].";
    }

    public boolean isManagedVanillaWhitelistCommand(String rawCommand) {
        if (!whitelistEnabled || rawCommand == null) {
            return false;
        }
        String trimmed = rawCommand.trim();
        while (trimmed.startsWith("/")) {
            trimmed = trimmed.substring(1).trim();
        }
        if (trimmed.isEmpty()) {
            return false;
        }
        int spaceIndex = -1;
        for (int i = 0; i < trimmed.length(); i++) {
            if (Character.isWhitespace(trimmed.charAt(i))) {
                spaceIndex = i;
                break;
            }
        }
        String label = (spaceIndex >= 0 ? trimmed.substring(0, spaceIndex) : trimmed).toLowerCase(java.util.Locale.ROOT);
        return "whitelist".equals(label) || "minecraft:whitelist".equals(label);
    }

    public boolean hasValidPendingLogin(UUID playerId) {
        if (!whitelistEnabled || playerId == null) {
            return false;
        }
        PendingLogin pending = pendingLoginAttempts.get(playerId);
        return pending != null && pending.expiresAt > System.currentTimeMillis();
    }

    private void enforceWhitelistTakeover(String trigger) {
        if (!whitelistEnabled) {
            return;
        }
        try {
            if (platform.disableVanillaWhitelist()) {
                platform.logInfo("GBCPlugin 白名单模块已启用（" + trigger
                        + "），已强制关闭游戏原版白名单并由 GBCPlugin 接管（包括 OP 在内均需通过网页授权）。");
            }
        } catch (Throwable error) {
            platform.logWarning("尝试关闭游戏原版白名单时出现异常（" + trigger + "）: " + error.getMessage());
        }
    }

    public String applyLoadedConfig(GBCModels.ConfigValues cfg, boolean isReload) {
        if (cfg == null) {
            return "配置加载失败。";
        }
        boolean nextWhitelistEnabled = cfg.whitelistEnabled;
        boolean nextCouponEnabled = cfg.couponEnabled;
        if (!nextWhitelistEnabled && !nextCouponEnabled) {
            return "modules.whitelist.enabled 和 modules.coupon.enabled 均已关闭，GBCPlugin 无需运行。";
        }

        final URI nextApiBase;
        try {
            nextApiBase = GBCUrlValidator.validateApiUrl(cfg.apiUrl);
        } catch (IllegalArgumentException exception) {
            return exception.getMessage();
        }

        String nextToken = cfg.pluginToken == null ? "" : cfg.pluginToken.trim();
        if (GBCUrlValidator.isBlank(nextToken) || GBCUrlValidator.isPlaceholderToken(nextToken)) {
            if (nextWhitelistEnabled) {
                return "已启用白名单模块，但未配置有效的 plugin-token。";
            }
            platform.logWarning("plugin-token 未配置，兑换请求将被拒绝。");
        }

        long timeoutSeconds = Math.max(1L, Math.min(10L, cfg.requestTimeoutSeconds));
        int nextRequestTimeoutMillis = (int) (timeoutSeconds * 1000L);
        int nextConnectTimeoutMillis = (int) (Math.min(2L, timeoutSeconds) * 1000L);
        int nextMaxItemAmount = Math.max(1, cfg.maxItemAmount);
        int nextHeartbeatIntervalSeconds = (int) Math.max(10L, Math.min(300L, cfg.heartbeatIntervalSeconds));

        synchronized (stateLock) {
            whitelistEnabled = nextWhitelistEnabled;
            couponEnabled = nextCouponEnabled;
            apiBase = nextApiBase;
            pluginToken = nextToken;
            requestTimeoutMillis = nextRequestTimeoutMillis;
            connectTimeoutMillis = nextConnectTimeoutMillis;
            maxItemAmount = nextMaxItemAmount;
            heartbeatIntervalSeconds = nextHeartbeatIntervalSeconds;
            if (couponEnabled && ledger == null) {
                ledger = new GBCDeliveryLedger(platform.getDataDir());
            }
            if (isReload) {
                serverHandshaked = false;
                lastUpgradeWarningAt.set(0L);
            }
        }
        return null;
    }

    public void restartBackgroundTasks() {
        cancelHeartbeat();
        itemCatalogSynced = false;
        long periodSeconds = heartbeatIntervalSeconds;
        if (whitelistEnabled) {
            cancelHeartbeatTask = platform.runSyncTimer(this::scheduleHeartbeat, periodSeconds, periodSeconds);
        } else if (!GBCUrlValidator.isBlank(pluginToken) && !GBCUrlValidator.isPlaceholderToken(pluginToken)) {
            cancelHeartbeatTask = platform.runSyncTimer(() -> sendHandshakeAsync(true), periodSeconds, periodSeconds);
        }
        if (!GBCUrlValidator.isBlank(pluginToken) && !GBCUrlValidator.isPlaceholderToken(pluginToken)) {
            sendHandshakeAsync(false);
            syncItemCatalogAsync();
        }
    }

    private void cancelHeartbeat() {
        Runnable handle = cancelHeartbeatTask;
        cancelHeartbeatTask = null;
        if (handle != null) {
            try {
                handle.run();
            } catch (Throwable ignored) {
                // ignore cancellation errors
            }
        }
    }

    // ==================== 白名单事件流程 ====================

    public GBCModels.PreLoginDecision onPreLogin(UUID playerId, String playerName, boolean isAsync) {
        if (!whitelistEnabled) {
            return GBCModels.PreLoginDecision.allow();
        }
        if (!isAsync) {
            pendingLoginAttempts.remove(playerId);
            platform.logSevere("预登录事件在同步线程触发，已按 fail-closed 拒绝登录。", null);
            return GBCModels.PreLoginDecision.deny("白名单服务不可用，请稍后重试。");
        }
        try {
            final long now = System.currentTimeMillis();
            final long prevPrune = lastPendingPruneAt.get();
            if ((pendingLoginAttempts.size() > 64 || now - prevPrune >= PENDING_PRUNE_INTERVAL_MS)
                    && lastPendingPruneAt.compareAndSet(prevPrune, now)) {
                Iterator<Map.Entry<UUID, PendingLogin>> iterator = pendingLoginAttempts.entrySet().iterator();
                while (iterator.hasNext()) {
                    if (iterator.next().getValue().expiresAt <= now) {
                        iterator.remove();
                    }
                }
            }
            String encodedName = URLEncoder.encode(playerName, "UTF-8").replace("+", "%20");
            URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/check/" + encodedName);
            HttpResult response = postJson(endpoint, null, null, null, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                pendingLoginAttempts.remove(playerId);
                return GBCModels.PreLoginDecision.deny(loginDeniedMessage(response.body));
            }
            JSONObject body = new JSONObject(response.body);
            if (!body.optBoolean("allowed", false)) {
                pendingLoginAttempts.remove(playerId);
                return GBCModels.PreLoginDecision.deny(loginDeniedMessage(response.body));
            }
            String attemptId = body.optString("loginAttemptId", "").trim();
            long expiresAt = body.optLong("expiresAt", 0L);
            if (GBCUrlValidator.isBlank(attemptId) || expiresAt <= System.currentTimeMillis()) {
                pendingLoginAttempts.remove(playerId);
                return GBCModels.PreLoginDecision.deny("白名单服务响应无效，请稍后重试。");
            }
            pendingLoginAttempts.put(playerId, new PendingLogin(playerName, attemptId, expiresAt));
            return GBCModels.PreLoginDecision.allow();
        } catch (IOException | RuntimeException exception) {
            pendingLoginAttempts.remove(playerId);
            platform.logWarning("白名单检查失败，已拒绝玩家 " + playerName + " 登录。");
            return GBCModels.PreLoginDecision.deny("白名单服务不可用，请稍后重试。");
        }
    }

    public void onPlayerJoin(final UUID playerId, final String playerName) {
        if (whitelistEnabled) {
            final PendingLogin pending = pendingLoginAttempts.remove(playerId);
            if (pending == null || pending.expiresAt <= System.currentTimeMillis()) {
                platform.kickPlayer(playerId, "登录确认已失效，请重新连接。");
                return;
            }
            platform.runAsync(() -> {
                final boolean confirmed = confirmJoin(pending);
                if (!confirmed) {
                    platform.runPlayerTask(playerId, () -> {
                        if (platform.isPlayerOnline(playerId)) {
                            platform.kickPlayer(playerId, "白名单服务未能确认登录，请稍后重试。");
                        }
                    });
                    return;
                }
                if (!platform.isPlayerOnline(playerId)) {
                    platform.runAsync(() -> sendLogout(pending.playerName));
                }
            });
        }

        if (couponEnabled) {
            platform.runPlayerTask(playerId, () -> {
                if (platform.isPlayerOnline(playerId)) {
                    deliverPendingForPlayer(playerId, playerName);
                }
            });
        }
    }

    public void onPlayerQuit(UUID playerId, String playerName) {
        if (!whitelistEnabled) {
            return;
        }
        pendingLoginAttempts.remove(playerId);
        platform.runAsync(() -> sendLogout(playerName));
    }

    private boolean confirmJoin(PendingLogin pending) {
        try {
            String encodedName = URLEncoder.encode(pending.playerName, "UTF-8").replace("+", "%20");
            URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/join/" + encodedName);
            for (int attempt = 0; attempt < 3 && System.currentTimeMillis() < pending.expiresAt; attempt++) {
                try {
                    HttpResult response = postJson(endpoint, pending.attemptId, null, null, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
                    if (response.statusCode == 200 && new JSONObject(response.body).optBoolean("ok", false)) {
                        return true;
                    }
                    if (response.statusCode != 408 && response.statusCode != 425 && response.statusCode < 500) {
                        return false;
                    }
                } catch (IOException exception) {
                    if (attempt == 2) {
                        throw exception;
                    }
                }
                Thread.sleep(200L * (attempt + 1));
            }
        } catch (InterruptedException exception) {
            Thread.currentThread().interrupt();
        } catch (IOException | RuntimeException exception) {
            platform.logWarning("确认玩家 " + pending.playerName + " 入服失败，将按 fail-closed 处理。");
        }
        return false;
    }

    private void sendLogout(String playerName) {
        try {
            String encodedName = URLEncoder.encode(playerName, "UTF-8").replace("+", "%20");
            URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/logout/" + encodedName);
            HttpResult response = postJson(endpoint, null, null, null, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                platform.logWarning("白名单服务未确认玩家 " + playerName + " 的离线状态，HTTP " + response.statusCode + "。");
            }
        } catch (IOException | RuntimeException exception) {
            platform.logWarning("上报玩家 " + playerName + " 离线状态失败。");
        }
    }

    private void sendHandshakeAsync(final boolean isPeriodicKeepalive) {
        final String serverVersion = platform.getServerVersion();
        final int intervalSec = heartbeatIntervalSeconds;
        platform.runAsync(() -> {
            try {
                URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/handshake");
                String payload = new JSONObject()
                        .put("serverVersion", serverVersion)
                        .put("pluginVersion", platform.getPluginVersion())
                        .put("heartbeatIntervalSeconds", intervalSec)
                        .toString();
                HttpResult response = postJson(endpoint, null, null, payload, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
                if (response.statusCode == 200) {
                    boolean wasConnected = serverHandshaked;
                    serverHandshaked = true;
                    if (!wasConnected) {
                        platform.logInfo(isPeriodicKeepalive
                                ? "已恢复与 Gbcserver-Go 的插件握手。"
                                : "已与 Gbcserver-Go 完成插件握手。");
                    }
                    if (!itemCatalogSynced) {
                        syncItemCatalogAsync();
                    }
                } else {
                    serverHandshaked = false;
                    platform.logWarning("插件握手未获服务确认，HTTP " + response.statusCode + "。");
                }
            } catch (Exception exception) {
                serverHandshaked = false;
                platform.logWarning("插件握手失败（将在下次心跳重试）: " + exception.getMessage());
            }
        });
    }

    private void syncItemCatalogAsync() {
        if (!itemCatalogSyncInFlight.compareAndSet(false, true)) {
            return;
        }
        final String serverVersion = platform.getServerVersion();
        final List<String> itemList = platform.collectServerItemIds();
        if (itemList == null || itemList.isEmpty()) {
            itemCatalogSyncInFlight.set(false);
            return;
        }
        platform.runAsync(() -> {
            try {
                JSONArray items = new JSONArray();
                for (String itemId : itemList) {
                    if (!GBCUrlValidator.isBlank(itemId)) {
                        items.put(itemId);
                    }
                }
                if (items.length() == 0) {
                    return;
                }
                URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/items/sync");
                String payload = new JSONObject()
                        .put("serverVersion", serverVersion)
                        .put("items", items)
                        .toString();
                HttpResult response = postJson(endpoint, null, null, payload,
                        Math.max(requestTimeoutMillis, 5000), MAX_WHITELIST_RESPONSE_BYTES);
                if (response.statusCode == 200) {
                    itemCatalogSynced = true;
                    platform.logInfo("已向 Gbcserver-Go 同步服务端物品库，共 " + items.length() + " 项。");
                } else {
                    platform.logWarning("同步服务端物品库未获确认，HTTP " + response.statusCode + "。");
                }
            } catch (Exception exception) {
                platform.logWarning("同步服务端物品库失败（不影响插件运行）: " + exception.getMessage());
            } finally {
                itemCatalogSyncInFlight.set(false);
            }
        });
    }

    private void scheduleHeartbeat() {
        enforceWhitelistTakeover("心跳巡检");
        final List<GBCModels.OnlinePlayer> online = platform.getOnlinePlayers();
        final String serverVersion = platform.getServerVersion();
        platform.runAsync(() -> sendHeartbeat(online, serverVersion));
    }

    private void sendHeartbeat(List<GBCModels.OnlinePlayer> online, String serverVersion) {
        JSONArray names = new JSONArray();
        for (GBCModels.OnlinePlayer player : online) {
            names.put(player.name);
        }
        try {
            URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/heartbeat");
            String payload = new JSONObject()
                    .put("players", names)
                    .put("serverVersion", serverVersion)
                    .put("heartbeatIntervalSeconds", heartbeatIntervalSeconds)
                    .toString();
            HttpResult response = postJson(endpoint, null, null, payload, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                serverHandshaked = false;
                platform.logWarning("在线心跳未获服务确认，HTTP " + response.statusCode + "。");
                return;
            }
            if (!serverHandshaked) {
                serverHandshaked = true;
                platform.logInfo("已恢复与 Gbcserver-Go 的插件通信。");
            }
            if (!itemCatalogSynced) {
                syncItemCatalogAsync();
            }
            JSONArray rejected = new JSONObject(response.body).optJSONArray("rejectedPlayers");
            if (rejected == null || rejected.length() == 0) {
                return;
            }
            List<UUID> kickIds = new ArrayList<>();
            for (GBCModels.OnlinePlayer player : online) {
                for (int i = 0; i < rejected.length(); i++) {
                    if (player.name.equalsIgnoreCase(rejected.optString(i))) {
                        kickIds.add(player.playerId);
                        break;
                    }
                }
            }
            for (final UUID playerId : kickIds) {
                platform.runPlayerTask(playerId, () -> {
                    if (platform.isPlayerOnline(playerId)) {
                        platform.kickPlayer(playerId, "账号状态已变更，请重新登录。");
                    }
                });
            }
        } catch (IOException | RuntimeException exception) {
            serverHandshaked = false;
            platform.logWarning("在线心跳失败；服务端租约到期后会停止累计在线时长。");
        }
    }

    // ==================== 兑换码指令与账本补发 ====================

    public void handleCouponCommand(final UUID playerId, final String currentPlayerName, final String couponCode) {
        if (!couponEnabled) {
            platform.sendPlayerMessage(playerId, "Coupon module is disabled on this server.");
            return;
        }
        if (GBCUrlValidator.isBlank(couponCode)) {
            platform.sendPlayerMessage(playerId, "Usage: /coupon <code>");
            return;
        }
        if (GBCUrlValidator.isBlank(pluginToken) || GBCUrlValidator.isPlaceholderToken(pluginToken)) {
            platform.sendPlayerMessage(playerId, "Coupon service is not configured.");
            return;
        }

        final GBCDeliveryLedger currentLedger = ledger;
        if (currentLedger != null && currentLedger.hasPendingDeliveries(playerId)) {
            platform.sendPlayerMessage(playerId, "A saved coupon reward is waiting. Retrying delivery now.");
            deliverPendingForPlayer(playerId, currentPlayerName);
            return;
        }
        if (!pendingCouponRequests.add(playerId)) {
            platform.sendPlayerMessage(playerId, "A coupon request is already being processed.");
            return;
        }

        final GBCDeliveryLedger.PendingRequest pendingRequest =
                currentLedger.getOrCreatePendingRequest(playerId, currentPlayerName, couponCode);
        if (GBCUrlValidator.isBlank(pendingRequest.requestId)) {
            pendingCouponRequests.remove(playerId);
            platform.sendPlayerMessage(playerId, "Coupon request could not be saved safely. Please try again later.");
            return;
        }

        final String playerName = pendingRequest.playerName;
        final String requestId = pendingRequest.requestId;
        final String redemptionKey = pendingRequest.redemptionKey;
        platform.sendPlayerMessage(playerId, "Validating coupon...");

        platform.runAsync(() -> {
            try {
                final GBCModels.CouponResponse response = requestCouponWithRetries(playerName, couponCode, requestId);
                platform.runSync(() -> {
                    pendingCouponRequests.remove(playerId);
                    if (response.success) {
                        if (!currentLedger.savePendingDelivery(playerId, playerName, requestId, redemptionKey, response.rewards)) {
                            platform.runPlayerTask(playerId, () -> {
                                if (platform.isPlayerOnline(playerId)) {
                                    platform.sendPlayerMessage(playerId,
                                            "Coupon was accepted, but its reward receipt could not be saved. Please retry after fixing server storage.");
                                }
                            });
                            return;
                        }
                        platform.runPlayerTask(playerId, () -> {
                            if (platform.isPlayerOnline(playerId)) {
                                deliverPendingForPlayer(playerId, playerName);
                            }
                        });
                    } else {
                        if (!response.retryable) {
                            currentLedger.clearPendingRequest(redemptionKey);
                        }
                        platform.runPlayerTask(playerId, () -> {
                            if (platform.isPlayerOnline(playerId)) {
                                platform.sendPlayerMessage(playerId, "Coupon failed: " + response.message);
                            }
                        });
                    }
                });
            } catch (Exception exception) {
                platform.logSevere("Coupon request failed for " + playerName, exception);
                platform.runSync(() -> {
                    pendingCouponRequests.remove(playerId);
                    platform.runPlayerTask(playerId, () -> {
                        if (platform.isPlayerOnline(playerId)) {
                            platform.sendPlayerMessage(playerId, "Coupon request failed. Please try again later.");
                        }
                    });
                });
            }
        });
    }

    public void deliverPendingForPlayer(UUID playerId, String playerName) {
        final GBCDeliveryLedger currentLedger = ledger;
        if (currentLedger == null || !deliveringPlayers.add(playerId)) {
            return;
        }
        try {
            List<GBCDeliveryLedger.PendingReceipt> receipts = currentLedger.listPendingDeliveries(playerId);
            for (GBCDeliveryLedger.PendingReceipt receipt : receipts) {
                if (receipt.rewards == null || receipt.rewards.isEmpty()) {
                    platform.sendPlayerMessage(playerId, "Coupon reward receipt is empty; it has been kept for retry.");
                    continue;
                }
                if (!platform.deliverItemRewards(playerId, receipt.rewards)) {
                    platform.logWarning("Pending coupon reward remains queued for player " + playerName + ".");
                    continue;
                }
                int totalAmount = 0;
                for (GBCModels.ItemReward reward : receipt.rewards) {
                    totalAmount += reward.amount;
                }
                platform.sendPlayerMessage(playerId,
                        "Coupon reward delivered: " + receipt.rewards.size() + " item type(s), " + totalAmount + " item(s).");
                if (!currentLedger.finalizeDeliveredReceipt(playerId, receipt.requestId, receipt.redemptionKey)) {
                    platform.logWarning("Delivered coupon receipt could not be finalized; it remains queued.");
                }
            }
        } finally {
            deliveringPlayers.remove(playerId);
        }
    }

    private GBCModels.CouponResponse requestCouponWithRetries(String playerName, String couponCode, String requestId) {
        GBCModels.CouponResponse lastResponse = GBCModels.CouponResponse.failure("Coupon service is temporarily unavailable.", true);
        for (int attempt = 0; attempt <= MAX_COUPON_AUTOMATIC_RETRIES; attempt++) {
            try {
                lastResponse = requestCoupon(playerName, couponCode, requestId);
                if (!lastResponse.retryable) {
                    return lastResponse;
                }
            } catch (IOException | RuntimeException exception) {
                platform.logWarning("Coupon request attempt " + (attempt + 1) + " failed; the same request ID will be retried.");
                lastResponse = GBCModels.CouponResponse.failure("Coupon service is temporarily unavailable.", true);
            }
            if (attempt == MAX_COUPON_AUTOMATIC_RETRIES) {
                return lastResponse;
            }
            try {
                Thread.sleep(1000L << attempt);
            } catch (InterruptedException exception) {
                Thread.currentThread().interrupt();
                return GBCModels.CouponResponse.failure("Coupon retry was interrupted; run the command again to resume.", true);
            }
        }
        return lastResponse;
    }

    private GBCModels.CouponResponse requestCoupon(String playerName, String couponCode, String requestId) throws IOException {
        URI endpoint = GBCUrlValidator.resolveEndpoint(apiBase, "/api");
        String payload = new JSONObject()
                .put("method", "useCoupon")
                .put("username", playerName)
                .put("code", couponCode)
                .put("requestId", requestId)
                .toString();

        HttpResult response = postJson(endpoint, null, requestId, payload,
                Math.max(8000, requestTimeoutMillis), MAX_COUPON_RESPONSE_BYTES);
        if (response.statusCode != HttpURLConnection.HTTP_OK) {
            platform.logWarning("Coupon API returned HTTP " + response.statusCode);
            return GBCModels.CouponResponse.failure("Service response: HTTP " + response.statusCode, isRetryableStatus(response.statusCode));
        }

        JSONObject json = new JSONObject(response.body);
        if (!json.optBoolean("success", false)) {
            return GBCModels.CouponResponse.failure(json.optString("message", "Coupon rejected."), false);
        }

        List<GBCModels.ItemReward> rewards = new ArrayList<>();
        JSONArray items = json.optJSONArray("items");
        if (items != null) {
            for (int i = 0; i < items.length(); i++) {
                JSONObject item = items.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                rewards.add(new GBCModels.ItemReward(
                        item.optString("itemId", ""),
                        item.optInt("amount", 0)));
            }
        }
        return GBCModels.CouponResponse.success(rewards);
    }

    private static String loginDeniedMessage(String rawBody) {
        try {
            JSONObject body = new JSONObject(rawBody);
            String reason = body.optString("reason", "");
            if ("not_authorized".equals(reason)) {
                return "登录失败：请先在网页端确认登录授权。";
            }
            if ("account_inactive".equals(reason)) {
                return "登录失败：账号未激活，请联系管理员。";
            }
            if ("account_banned".equals(reason)) {
                return "登录失败：账号已被封禁。";
            }
        } catch (RuntimeException ignored) {
            // fail-closed
        }
        return "登录失败：白名单服务拒绝或暂不可用。";
    }

    // ==================== HTTP 通信与协议头校验 ====================

    private HttpResult postJson(URI endpoint, String loginAttemptId, String requestId, String jsonBody,
                                int readTimeoutMs, int maxBytes) throws IOException {
        HttpURLConnection connection = null;
        try {
            URL url = endpoint.toURL();
            connection = (HttpURLConnection) url.openConnection();
            connection.setRequestMethod("POST");
            connection.setConnectTimeout(Math.max(500, Math.min(connectTimeoutMillis, readTimeoutMs)));
            connection.setReadTimeout(readTimeoutMs);
            connection.setInstanceFollowRedirects(false);
            connection.setDoOutput(true);
            connection.setRequestProperty("Authorization", "Bearer " + pluginToken);
            connection.setRequestProperty("Accept", "application/json");
            connection.setRequestProperty(HEADER_PLUGIN_NAME, PLUGIN_ID);
            connection.setRequestProperty(HEADER_PLUGIN_VERSION, platform.getPluginVersion());
            connection.setRequestProperty(HEADER_PLUGIN_PROTOCOL, String.valueOf(PLUGIN_PROTOCOL_VERSION));

            if (!GBCUrlValidator.isBlank(loginAttemptId)) {
                connection.setRequestProperty("X-Login-Attempt-ID", loginAttemptId);
            }
            if (!GBCUrlValidator.isBlank(requestId)) {
                connection.setRequestProperty("X-Request-ID", requestId);
            }
            if (jsonBody != null) {
                byte[] bytes = jsonBody.getBytes(StandardCharsets.UTF_8);
                connection.setRequestProperty("Content-Type", "application/json; charset=UTF-8");
                connection.setFixedLengthStreamingMode(bytes.length);
                try (OutputStream output = connection.getOutputStream()) {
                    output.write(bytes);
                }
            } else {
                connection.setFixedLengthStreamingMode(0);
                try (OutputStream output = connection.getOutputStream()) {
                    output.flush();
                }
            }

            int statusCode = connection.getResponseCode();
            inspectServerVersionHeaders(connection);
            InputStream stream = statusCode >= 200 && statusCode < 300
                    ? connection.getInputStream()
                    : connection.getErrorStream();
            String body = "";
            if (stream != null) {
                try (InputStream in = stream) {
                    body = readBody(in, maxBytes);
                }
            }
            return new HttpResult(statusCode, body);
        } catch (IOException ex) {
            if (connection != null) {
                connection.disconnect();
            }
            throw ex;
        }
    }

    private void inspectServerVersionHeaders(HttpURLConnection connection) {
        String upgradeRequired = connection.getHeaderField(HEADER_UPGRADE_REQUIRED);
        if (GBCUrlValidator.isBlank(upgradeRequired) || !"true".equalsIgnoreCase(upgradeRequired.trim())) {
            return;
        }
        long now = System.currentTimeMillis();
        long previous = lastUpgradeWarningAt.get();
        if (now - previous < UPGRADE_WARNING_COOLDOWN_MS) {
            return;
        }
        if (!lastUpgradeWarningAt.compareAndSet(previous, now)) {
            return;
        }
        String serverProto = connection.getHeaderField(HEADER_SERVER_PROTOCOL);
        String serverMinProto = connection.getHeaderField(HEADER_SERVER_MIN_PROTOCOL);
        String upgradeMessage = connection.getHeaderField(HEADER_UPGRADE_MESSAGE);
        platform.logWarning("[版本兼容性提示] 服务端返回升级建议 (" + upgradeRequired + ")"
                + "：当前插件 GBCPlugin v" + platform.getPluginVersion() + " (protocol " + PLUGIN_PROTOCOL_VERSION + ")"
                + "，服务端协议=" + (serverProto == null ? "unknown" : serverProto)
                + "，最低兼容协议=" + (serverMinProto == null ? "unknown" : serverMinProto)
                + (GBCUrlValidator.isBlank(upgradeMessage) ? "" : "；说明：" + upgradeMessage));
    }

    private static String readBody(InputStream stream, int maxBytes) throws IOException {
        ByteArrayOutputStream buffer = new ByteArrayOutputStream();
        byte[] chunk = new byte[4096];
        int total = 0;
        int read;
        while ((read = stream.read(chunk)) != -1) {
            total += read;
            if (total > maxBytes) {
                throw new IOException("API response exceeded limit.");
            }
            buffer.write(chunk, 0, read);
        }
        return new String(buffer.toByteArray(), StandardCharsets.UTF_8);
    }

    private static boolean isRetryableStatus(int statusCode) {
        return statusCode == 408 || statusCode == 425 || statusCode == 429 || statusCode >= 500;
    }
}
