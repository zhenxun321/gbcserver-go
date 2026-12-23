package com.gbc.plugin;

import org.bukkit.Bukkit;
import org.bukkit.Material;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.command.PluginCommand;
import org.bukkit.configuration.ConfigurationSection;
import org.bukkit.configuration.file.FileConfiguration;
import org.bukkit.configuration.file.YamlConfiguration;
import org.bukkit.entity.Entity;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.EventPriority;
import org.bukkit.event.Listener;
import org.bukkit.event.player.AsyncPlayerPreLoginEvent;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.inventory.ItemStack;
import org.bukkit.plugin.Plugin;
import org.bukkit.plugin.java.JavaPlugin;
import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.lang.reflect.Method;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URI;
import java.net.URL;
import java.net.URLEncoder;
import java.net.UnknownHostException;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicLong;
import java.util.function.Consumer;
import java.util.logging.Level;

public final class GBCPlugin extends JavaPlugin implements Listener {
    private static final String PLUGIN_ID = "GBCPlugin";
    private static final int PLUGIN_PROTOCOL_VERSION = 2;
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

    private URI apiBase;
    private String pluginToken;
    private String pluginVersion;
    private int requestTimeoutMillis;
    private int connectTimeoutMillis;

    private boolean whitelistEnabled;
    private boolean couponEnabled;
    private int maxItemAmount;
    private int heartbeatIntervalSeconds = 30;
    private volatile boolean serverHandshaked = false;

    private final Map<UUID, PendingLogin> pendingLoginAttempts = new ConcurrentHashMap<>();
    private final Set<UUID> pendingCouponRequests = ConcurrentHashMap.newKeySet();
    private final Set<UUID> deliveringPlayers = ConcurrentHashMap.newKeySet();
    private final Object stateLock = new Object();
    private final AtomicLong lastUpgradeWarningAt = new AtomicLong(0L);
    private final AtomicLong lastPendingPruneAt = new AtomicLong(0L);
    private File deliveryLedgerFile;
    private FileConfiguration deliveryLedger;
    private volatile Object scheduledHeartbeatTask;

    // Folia 兼容反射缓存（普通 Bukkit/Spigot/Paper 下为 false）
    private volatile boolean foliaChecked = false;
    private volatile boolean foliaServer = false;
    private Method getAsyncSchedulerMethod;
    private Method asyncRunNowMethod;
    private Method getGlobalRegionSchedulerMethod;
    private Method globalExecuteMethod;
    private Method globalRunAtFixedRateMethod;
    private Method getEntitySchedulerMethod;
    private Method entityRunMethod;

    @Override
    public void onEnable() {
        initSchedulerCompat();
        saveDefaultConfig();
        reloadConfig();

        pluginVersion = getDescription().getVersion();
        String configError = applyLoadedConfig(getConfig(), false);
        if (configError != null) {
            getLogger().severe(configError);
            getServer().getPluginManager().disablePlugin(this);
            return;
        }

        PluginCommand couponCommand = getCommand("coupon");
        if (couponCommand != null) {
            couponCommand.setExecutor(this);
        } else if (couponEnabled) {
            getLogger().severe("plugin.yml 中缺少 coupon 命令定义。");
            getServer().getPluginManager().disablePlugin(this);
            return;
        }

        PluginCommand gbcCommand = getCommand("gbc");
        if (gbcCommand != null) {
            gbcCommand.setExecutor(this);
        }

        getServer().getPluginManager().registerEvents(this, this);
        restartBackgroundTasks();

        getLogger().info("GBCPlugin v" + pluginVersion + " (protocol " + PLUGIN_PROTOCOL_VERSION + ") 已启用"
                + " [whitelist=" + whitelistEnabled + ", coupon=" + couponEnabled + "]。");
    }

    private String applyLoadedConfig(FileConfiguration config, boolean isReload) {
        boolean nextWhitelistEnabled = config.getBoolean("modules.whitelist.enabled", true);
        boolean nextCouponEnabled = config.getBoolean("modules.coupon.enabled", true);
        if (!nextWhitelistEnabled && !nextCouponEnabled) {
            return "modules.whitelist.enabled 和 modules.coupon.enabled 均已关闭，GBCPlugin 无需运行。";
        }

        final URI nextApiBase;
        try {
            nextApiBase = validateApiUrl(config.getString("api-url", "http://127.0.0.1:18094"));
        } catch (IllegalArgumentException exception) {
            return exception.getMessage();
        }

        String nextToken = config.getString("plugin-token", "").trim();
        if (isBlank(nextToken) || isPlaceholderToken(nextToken)) {
            if (nextWhitelistEnabled) {
                return "已启用白名单模块，但未配置有效的 plugin-token。";
            }
            getLogger().warning("plugin-token 未配置，兑换请求将被拒绝。");
        }

        long timeoutSeconds = Math.max(1L, Math.min(10L, config.getLong("request-timeout-seconds", 3)));
        int nextRequestTimeoutMillis = (int) (timeoutSeconds * 1000L);
        int nextConnectTimeoutMillis = (int) (Math.min(2L, timeoutSeconds) * 1000L);
        int nextMaxItemAmount = Math.max(1, config.getInt("modules.coupon.max-item-amount", 2304));
        int nextHeartbeatIntervalSeconds = (int) Math.max(10L, Math.min(300L, config.getLong("modules.whitelist.heartbeat-interval-seconds", 30)));

        synchronized (stateLock) {
            whitelistEnabled = nextWhitelistEnabled;
            couponEnabled = nextCouponEnabled;
            apiBase = nextApiBase;
            pluginToken = nextToken;
            requestTimeoutMillis = nextRequestTimeoutMillis;
            connectTimeoutMillis = nextConnectTimeoutMillis;
            maxItemAmount = nextMaxItemAmount;
            heartbeatIntervalSeconds = nextHeartbeatIntervalSeconds;
            if (couponEnabled && deliveryLedger == null) {
                deliveryLedgerFile = new File(getDataFolder(), "pending-deliveries.yml");
                deliveryLedger = deliveryLedgerFile.isFile()
                        ? YamlConfiguration.loadConfiguration(deliveryLedgerFile)
                        : new YamlConfiguration();
            }
            if (isReload) {
                serverHandshaked = false;
                lastUpgradeWarningAt.set(0L);
            }
        }
        return null;
    }

    private void restartBackgroundTasks() {
        cancelHeartbeatTask();
        long periodTicks = heartbeatIntervalSeconds * 20L;
        if (whitelistEnabled) {
            scheduledHeartbeatTask = runSyncTimer(this::scheduleHeartbeat, periodTicks, periodTicks);
        } else if (!isBlank(pluginToken) && !isPlaceholderToken(pluginToken)) {
            scheduledHeartbeatTask = runSyncTimer(() -> sendHandshakeAsync(true), periodTicks, periodTicks);
        }
        if (!isBlank(pluginToken) && !isPlaceholderToken(pluginToken)) {
            sendHandshakeAsync(false);
            syncItemCatalogAsync();
        }
    }

    private void cancelHeartbeatTask() {
        Object task = scheduledHeartbeatTask;
        scheduledHeartbeatTask = null;
        if (task == null) {
            return;
        }
        try {
            Method cancelMethod = task.getClass().getMethod("cancel");
            cancelMethod.invoke(task);
        } catch (Throwable ignored) {
            // 忽略兼容调度器取消异常
        }
    }

    @Override
    public void onDisable() {
        cancelHeartbeatTask();
        serverHandshaked = false;
        lastUpgradeWarningAt.set(0L);
        pendingLoginAttempts.clear();
        pendingCouponRequests.clear();
        deliveringPlayers.clear();
        getLogger().info("GBCPlugin 已停用。");
    }

    // ==================== 白名单模块事件 ====================

    @EventHandler(priority = EventPriority.LOWEST)
    public void onAsyncPreLogin(AsyncPlayerPreLoginEvent event) {
        if (!whitelistEnabled) {
            return;
        }
        // 若服务端异常地在主线程触发该事件，也拒绝登录，绝不在主线程等待网络。
        if (!event.isAsynchronous()) {
            pendingLoginAttempts.remove(event.getUniqueId());
            event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, "白名单服务不可用，请稍后重试。");
            getLogger().severe("AsyncPlayerPreLoginEvent 在同步线程触发，已按 fail-closed 拒绝登录。");
            return;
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
            String encodedName = URLEncoder.encode(event.getName(), "UTF-8").replace("+", "%20");
            URI endpoint = resolveEndpoint("/check/" + encodedName);
            HttpResult response = postJson(endpoint, null, null, null, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                pendingLoginAttempts.remove(event.getUniqueId());
                event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, loginDeniedMessage(response.body));
                return;
            }
            JSONObject body = new JSONObject(response.body);
            if (!body.optBoolean("allowed", false)) {
                pendingLoginAttempts.remove(event.getUniqueId());
                event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, loginDeniedMessage(response.body));
                return;
            }
            String attemptId = body.optString("loginAttemptId", "").trim();
            long expiresAt = body.optLong("expiresAt", 0L);
            if (isBlank(attemptId) || expiresAt <= System.currentTimeMillis()) {
                pendingLoginAttempts.remove(event.getUniqueId());
                event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, "白名单服务响应无效，请稍后重试。");
                return;
            }
            pendingLoginAttempts.put(event.getUniqueId(), new PendingLogin(event.getName(), attemptId, expiresAt));
        } catch (IOException | RuntimeException exception) {
            pendingLoginAttempts.remove(event.getUniqueId());
            event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, "白名单服务不可用，请稍后重试。");
            getLogger().warning("白名单检查失败，已拒绝玩家 " + event.getName() + " 登录。");
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onPlayerJoin(PlayerJoinEvent event) {
        final Player player = event.getPlayer();
        final UUID playerId = player.getUniqueId();

        if (whitelistEnabled) {
            final PendingLogin pending = pendingLoginAttempts.remove(playerId);
            if (pending == null || pending.expiresAt <= System.currentTimeMillis()) {
                player.kickPlayer("登录确认已失效，请重新连接。");
                return;
            }
            runAsync(() -> {
                final boolean confirmed = confirmJoin(pending);
                final Player current = Bukkit.getPlayer(playerId);
                if (!confirmed) {
                    if (current != null) {
                        runPlayerTask(current, () -> {
                            Player latest = Bukkit.getPlayer(playerId);
                            if (latest != null) {
                                latest.kickPlayer("白名单服务未能确认登录，请稍后重试。");
                            }
                        });
                    }
                    return;
                }
                // 玩家可能在确认请求返回前离开；再次登出可收敛请求竞态。
                if (current == null) {
                    runAsync(() -> sendLogout(pending.playerName));
                }
            });
        }

        if (couponEnabled) {
            runPlayerTask(player, () -> {
                Player current = Bukkit.getPlayer(playerId);
                if (current != null && current.isOnline()) {
                    deliverPendingForPlayer(current);
                }
            });
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onPlayerQuit(PlayerQuitEvent event) {
        if (!whitelistEnabled) {
            return;
        }
        final String playerName = event.getPlayer().getName();
        pendingLoginAttempts.remove(event.getPlayer().getUniqueId());
        runAsync(() -> sendLogout(playerName));
    }

    private boolean confirmJoin(PendingLogin pending) {
        try {
            String encodedName = URLEncoder.encode(pending.playerName, "UTF-8").replace("+", "%20");
            URI endpoint = resolveEndpoint("/join/" + encodedName);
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
            getLogger().warning("确认玩家 " + pending.playerName + " 入服失败，将按 fail-closed 处理。");
        }
        return false;
    }

    private void sendLogout(String playerName) {
        try {
            String encodedName = URLEncoder.encode(playerName, "UTF-8").replace("+", "%20");
            URI endpoint = resolveEndpoint("/logout/" + encodedName);
            HttpResult response = postJson(endpoint, null, null, null, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                getLogger().warning("白名单服务未确认玩家 " + playerName + " 的离线状态，HTTP " + response.statusCode + "。");
            }
        } catch (IOException | RuntimeException exception) {
            getLogger().warning("上报玩家 " + playerName + " 离线状态失败。");
        }
    }

    private void sendHandshakeAsync(boolean isPeriodicKeepalive) {
        final String serverVersion = getServer().getVersion();
        final int intervalSec = heartbeatIntervalSeconds;
        runAsync(() -> {
            try {
                URI endpoint = resolveEndpoint("/handshake");
                String payload = new JSONObject()
                        .put("serverVersion", serverVersion)
                        .put("pluginVersion", pluginVersion)
                        .put("heartbeatIntervalSeconds", intervalSec)
                        .toString();
                HttpResult response = postJson(endpoint, null, null, payload, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
                if (response.statusCode == 200) {
                    boolean wasConnected = serverHandshaked;
                    serverHandshaked = true;
                    if (!wasConnected) {
                        getLogger().info(isPeriodicKeepalive
                                ? "已恢复与 Gbcserver-Go 的插件握手。"
                                : "已与 Gbcserver-Go 完成插件握手。");
                    }
                } else {
                    serverHandshaked = false;
                    getLogger().warning("插件握手未获服务确认，HTTP " + response.statusCode + "。");
                }
            } catch (Exception exception) {
                serverHandshaked = false;
                getLogger().warning("插件握手失败（将在下次心跳重试）: " + exception.getMessage());
            }
        });
    }

    private void syncItemCatalogAsync() {
        final String serverVersion = getServer().getVersion();
        runAsync(() -> {
            try {
                JSONArray items = collectServerItemIds();
                if (items.length() == 0) {
                    return;
                }
                URI endpoint = resolveEndpoint("/items/sync");
                String payload = new JSONObject()
                        .put("serverVersion", serverVersion)
                        .put("items", items)
                        .toString();
                HttpResult response = postJson(endpoint, null, null, payload, Math.max(requestTimeoutMillis, 5000), MAX_WHITELIST_RESPONSE_BYTES);
                if (response.statusCode == 200) {
                    getLogger().info("已向 Gbcserver-Go 同步服务端物品库，共 " + items.length() + " 项。");
                } else {
                    getLogger().warning("同步服务端物品库未获确认，HTTP " + response.statusCode + "。");
                }
            } catch (Exception exception) {
                getLogger().warning("同步服务端物品库失败（不影响插件运行）: " + exception.getMessage());
            }
        });
    }

    private JSONArray collectServerItemIds() {
        JSONArray items = new JSONArray();
        for (Material material : Material.values()) {
            if (material == null || material == Material.AIR || material.name().startsWith("LEGACY_") || !isItemMaterial(material)) {
                continue;
            }
            String itemId;
            try {
                itemId = material.getKey().toString();
            } catch (Throwable ignored) {
                itemId = "minecraft:" + material.name().toLowerCase(Locale.ROOT);
            }
            if (!isBlank(itemId)) {
                items.put(itemId);
            }
        }
        return items;
    }

    private void scheduleHeartbeat() {
        final List<OnlinePlayer> online = new ArrayList<>();
        for (Player player : Bukkit.getOnlinePlayers()) {
            online.add(new OnlinePlayer(player.getUniqueId(), player.getName()));
        }
        final String serverVersion = getServer().getVersion();
        runAsync(() -> sendHeartbeat(online, serverVersion));
    }

    private void sendHeartbeat(List<OnlinePlayer> online, String serverVersion) {
        JSONArray names = new JSONArray();
        for (OnlinePlayer player : online) {
            names.put(player.name);
        }
        try {
            URI endpoint = resolveEndpoint("/heartbeat");
            String payload = new JSONObject()
                    .put("players", names)
                    .put("serverVersion", serverVersion)
                    .put("heartbeatIntervalSeconds", heartbeatIntervalSeconds)
                    .toString();
            HttpResult response = postJson(endpoint, null, null, payload, requestTimeoutMillis, MAX_WHITELIST_RESPONSE_BYTES);
            if (response.statusCode != 200) {
                serverHandshaked = false;
                getLogger().warning("在线心跳未获服务确认，HTTP " + response.statusCode + "。");
                return;
            }
            if (!serverHandshaked) {
                serverHandshaked = true;
                getLogger().info("已恢复与 Gbcserver-Go 的插件通信。");
            }
            JSONArray rejected = new JSONObject(response.body).optJSONArray("rejectedPlayers");
            if (rejected == null || rejected.length() == 0) {
                return;
            }
            final List<UUID> kickIds = new ArrayList<>();
            for (OnlinePlayer player : online) {
                for (int index = 0; index < rejected.length(); index++) {
                    if (player.name.equalsIgnoreCase(rejected.optString(index))) {
                        kickIds.add(player.playerId);
                        break;
                    }
                }
            }
            for (final UUID playerId : kickIds) {
                final Player player = Bukkit.getPlayer(playerId);
                if (player != null) {
                    runPlayerTask(player, () -> {
                        Player target = Bukkit.getPlayer(playerId);
                        if (target != null) {
                            target.kickPlayer("账号状态已变更，请重新登录。");
                        }
                    });
                }
            }
        } catch (IOException | RuntimeException exception) {
            serverHandshaked = false;
            getLogger().warning("在线心跳失败；服务端租约到期后会停止累计在线时长。");
        }
    }

    private String loginDeniedMessage(String rawBody) {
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
            // 非 JSON 错误体不能变成登录许可。
        }
        return "登录失败：白名单服务拒绝或暂不可用。";
    }

    // ==================== 兑换码模块命令与账本 ====================

    private boolean handleAdminCommand(CommandSender sender, String[] args) {
        if (!sender.hasPermission("gbc.admin")) {
            sender.sendMessage("You do not have permission to run this command.");
            return true;
        }
        if (args.length != 1 || !"reload".equalsIgnoreCase(args[0])) {
            sender.sendMessage("Usage: /gbc reload");
            return true;
        }
        reloadConfig();
        String configError = applyLoadedConfig(getConfig(), true);
        if (configError != null) {
            sender.sendMessage("GBCPlugin reload failed (kept previous config): " + configError);
            getLogger().warning("执行 /gbc reload 失败（已保留旧配置）：" + configError);
            return true;
        }
        restartBackgroundTasks();
        String summary = "GBCPlugin configuration reloaded [whitelist=" + whitelistEnabled
                + ", coupon=" + couponEnabled
                + ", heartbeat=" + heartbeatIntervalSeconds + "s].";
        sender.sendMessage(summary);
        getLogger().info("已通过 /gbc reload 重载配置并重建后台任务。");
        return true;
    }

    @Override
    public boolean onCommand(CommandSender sender, Command command, String label, String[] args) {
        if ("gbc".equalsIgnoreCase(command.getName())) {
            return handleAdminCommand(sender, args);
        }
        if (!couponEnabled) {
            sender.sendMessage("Coupon module is disabled on this server.");
            return true;
        }
        if (!(sender instanceof Player)) {
            sender.sendMessage("Only players can use this command.");
            return true;
        }
        final Player player = (Player) sender;
        if (args.length != 1 || isBlank(args[0])) {
            player.sendMessage("Usage: /coupon <code>");
            return true;
        }
        if (isBlank(pluginToken) || isPlaceholderToken(pluginToken)) {
            player.sendMessage("Coupon service is not configured.");
            return true;
        }

        final UUID playerId = player.getUniqueId();
        if (hasPendingDeliveries(playerId)) {
            player.sendMessage("A saved coupon reward is waiting. Retrying delivery now.");
            deliverPendingForPlayer(player);
            return true;
        }
        if (!pendingCouponRequests.add(playerId)) {
            player.sendMessage("A coupon request is already being processed.");
            return true;
        }

        final String currentPlayerName = player.getName();
        final String couponCode = args[0];
        final PendingRequest pendingRequest = getOrCreatePendingRequest(playerId, currentPlayerName, couponCode);
        if (isBlank(pendingRequest.requestId)) {
            pendingCouponRequests.remove(playerId);
            player.sendMessage("Coupon request could not be saved safely. Please try again later.");
            return true;
        }
        final String playerName = pendingRequest.playerName;
        final String requestId = pendingRequest.requestId;
        final String redemptionPath = pendingRequestPath(playerId, couponCode);
        player.sendMessage("Validating coupon...");

        runAsync(() -> {
            try {
                final CouponResponse response = requestCouponWithRetries(playerName, couponCode, requestId);
                runSync(() -> {
                    pendingCouponRequests.remove(playerId);
                    if (response.success) {
                        if (!savePendingDelivery(playerId, playerName, requestId, redemptionPath, response.rewards)) {
                            Player target = Bukkit.getPlayer(playerId);
                            if (target != null && target.isOnline()) {
                                runPlayerTask(target, () -> {
                                    if (target.isOnline()) {
                                        target.sendMessage("Coupon was accepted, but its reward receipt could not be saved. Please retry after fixing server storage.");
                                    }
                                });
                            }
                            return;
                        }
                        Player target = Bukkit.getPlayer(playerId);
                        if (target != null && target.isOnline()) {
                            runPlayerTask(target, () -> {
                                if (target.isOnline()) {
                                    deliverPendingForPlayer(target);
                                }
                            });
                        }
                    } else {
                        if (!response.retryable) {
                            clearPendingRequestPath(redemptionPath);
                        }
                        Player target = Bukkit.getPlayer(playerId);
                        if (target != null && target.isOnline()) {
                            runPlayerTask(target, () -> {
                                if (target.isOnline()) {
                                    target.sendMessage("Coupon failed: " + response.message);
                                }
                            });
                        }
                    }
                });
            } catch (Exception exception) {
                getLogger().log(Level.WARNING, "Coupon request failed for " + playerName, exception);
                runSync(() -> {
                    pendingCouponRequests.remove(playerId);
                    Player target = Bukkit.getPlayer(playerId);
                    if (target != null && target.isOnline()) {
                        runPlayerTask(target, () -> {
                            if (target.isOnline()) {
                                target.sendMessage("Coupon request failed. Please try again later.");
                            }
                        });
                    }
                });
            }
        });
        return true;
    }

    private CouponResponse requestCouponWithRetries(String playerName, String couponCode, String requestId) {
        CouponResponse lastResponse = CouponResponse.failure("Coupon service is temporarily unavailable.", true);
        for (int attempt = 0; attempt <= MAX_COUPON_AUTOMATIC_RETRIES; attempt++) {
            try {
                lastResponse = requestCoupon(playerName, couponCode, requestId);
                if (!lastResponse.retryable) {
                    return lastResponse;
                }
            } catch (IOException | RuntimeException exception) {
                getLogger().warning("Coupon request attempt " + (attempt + 1) + " failed; the same request ID will be retried.");
                lastResponse = CouponResponse.failure("Coupon service is temporarily unavailable.", true);
            }

            if (attempt == MAX_COUPON_AUTOMATIC_RETRIES) {
                return lastResponse;
            }
            try {
                Thread.sleep(1000L << attempt);
            } catch (InterruptedException exception) {
                Thread.currentThread().interrupt();
                return CouponResponse.failure("Coupon retry was interrupted; run the command again to resume.", true);
            }
        }
        return lastResponse;
    }

    private CouponResponse requestCoupon(String playerName, String couponCode, String requestId) throws IOException {
        URI endpoint = resolveEndpoint("/api");
        String payload = new JSONObject()
                .put("method", "useCoupon")
                .put("username", playerName)
                .put("code", couponCode)
                .put("requestId", requestId)
                .toString();

        HttpResult response = postJson(endpoint, null, requestId, payload, Math.max(8000, requestTimeoutMillis), MAX_COUPON_RESPONSE_BYTES);
        if (response.statusCode != HttpURLConnection.HTTP_OK) {
            getLogger().warning("Coupon API returned HTTP " + response.statusCode);
            return CouponResponse.failure("Service response: HTTP " + response.statusCode, isRetryableStatus(response.statusCode));
        }

        JSONObject json = new JSONObject(response.body);
        if (!json.optBoolean("success", false)) {
            return CouponResponse.failure(json.optString("message", "Coupon rejected."), false);
        }

        List<ItemReward> rewards = new ArrayList<>();
        JSONArray items = json.optJSONArray("items");
        if (items != null) {
            for (int index = 0; index < items.length(); index++) {
                JSONObject item = items.optJSONObject(index);
                if (item == null) {
                    continue;
                }
                rewards.add(new ItemReward(
                        item.optString("itemId", ""),
                        item.optInt("amount", 0)));
            }
        }
        return CouponResponse.success(rewards);
    }

    private boolean deliverRewards(Player player, List<ItemReward> rewards, String couponCode) {
        if (rewards == null || rewards.isEmpty()) {
            player.sendMessage("Coupon reward receipt is empty; it has been kept for retry.");
            return false;
        }

        List<ItemStack> preparedItems = new ArrayList<>();
        int receivedAmount = 0;
        for (ItemReward reward : rewards) {
            List<ItemStack> itemStacks = createItemStacks(reward.itemId, reward.amount);
            if (itemStacks == null || itemStacks.isEmpty()) {
                player.sendMessage("Coupon rewards contain an invalid item. The receipt is kept for retry after the item configuration is fixed.");
                return false;
            }
            preparedItems.addAll(itemStacks);
            receivedAmount += reward.amount;
        }

        for (ItemStack itemStack : preparedItems) {
            Map<Integer, ItemStack> leftovers = player.getInventory().addItem(itemStack);
            for (ItemStack item : leftovers.values()) {
                player.getWorld().dropItemNaturally(player.getLocation(), item);
            }
        }
        player.saveData();

        player.sendMessage("Coupon reward delivered: " + rewards.size()
                + " item type(s), " + receivedAmount + " item(s).");
        if (!isBlank(couponCode)) {
            player.sendMessage("Code: " + couponCode);
        }
        return true;
    }

    private boolean savePendingDelivery(UUID playerId, String playerName, String requestId,
                                        String redemptionPath, List<ItemReward> rewards) {
        synchronized (stateLock) {
            String path = pendingDeliveryPath(playerId, requestId);
            deliveryLedger.set(path + ".player-name", playerName);
            deliveryLedger.set(path + ".redemption-path", redemptionPath);
            List<Map<String, Object>> serialized = new ArrayList<>();
            for (ItemReward reward : rewards) {
                Map<String, Object> entry = new LinkedHashMap<>();
                entry.put("itemId", reward.itemId);
                entry.put("amount", reward.amount);
                serialized.add(entry);
            }
            deliveryLedger.set(path + ".items", serialized);
            if (persistDeliveryLedger()) {
                return true;
            }
            deliveryLedger.set(path, null);
            return false;
        }
    }

    private boolean hasPendingDeliveries(UUID playerId) {
        synchronized (stateLock) {
            if (deliveryLedger == null) {
                return false;
            }
            ConfigurationSection section = deliveryLedger.getConfigurationSection("pending-deliveries." + playerId);
            return section != null && !section.getKeys(false).isEmpty();
        }
    }

    private void deliverPendingForPlayer(Player player) {
        UUID playerId = player.getUniqueId();
        if (!deliveringPlayers.add(playerId)) {
            return;
        }
        try {
            List<String> requestIds;
            synchronized (stateLock) {
                if (deliveryLedger == null) {
                    return;
                }
                ConfigurationSection section = deliveryLedger.getConfigurationSection("pending-deliveries." + playerId);
                if (section == null) {
                    return;
                }
                requestIds = new ArrayList<>(section.getKeys(false));
            }

            for (String requestId : requestIds) {
                String path = pendingDeliveryPath(playerId, requestId);
                List<ItemReward> rewards;
                String redemptionPath;
                synchronized (stateLock) {
                    ConfigurationSection receipt = deliveryLedger.getConfigurationSection(path);
                    if (receipt == null) {
                        continue;
                    }
                    rewards = readPendingRewards(receipt.getMapList("items"));
                    redemptionPath = receipt.getString("redemption-path", "");
                }
                if (!deliverRewards(player, rewards, null)) {
                    getLogger().warning("Pending coupon reward remains queued for player " + player.getName() + ".");
                    continue;
                }

                if (!finalizeDeliveredReceipt(path, redemptionPath)) {
                    getLogger().warning("Delivered coupon receipt could not be finalized; it remains queued and may be delivered again after restart.");
                }
            }
        } finally {
            deliveringPlayers.remove(playerId);
        }
    }

    private List<ItemReward> readPendingRewards(List<Map<?, ?>> entries) {
        List<ItemReward> rewards = new ArrayList<>();
        if (entries == null) {
            return rewards;
        }
        for (Map<?, ?> entry : entries) {
            Object itemId = entry.get("itemId");
            Object amount = entry.get("amount");
            if (!(itemId instanceof String) || !(amount instanceof Number)) {
                return Collections.emptyList();
            }
            rewards.add(new ItemReward((String) itemId, ((Number) amount).intValue()));
        }
        return rewards;
    }

    private String pendingDeliveryPath(UUID playerId, String requestId) {
        return "pending-deliveries." + playerId + "." + requestId;
    }

    private boolean finalizeDeliveredReceipt(String path, String redemptionPath) {
        synchronized (stateLock) {
            String previousRequestId = "";
            String usernamePath = "";
            String previousPlayerName = "";
            if (!isBlank(redemptionPath)) {
                previousRequestId = getConfig().getString(redemptionPath, "");
                usernamePath = pendingRequestUsernamePath(redemptionPath);
                previousPlayerName = isBlank(usernamePath) ? "" : getConfig().getString(usernamePath, "");
                if (!isBlank(previousRequestId) || !isBlank(previousPlayerName)) {
                    getConfig().set(redemptionPath, null);
                    if (!isBlank(usernamePath)) {
                        getConfig().set(usernamePath, null);
                    }
                    if (!persistConfig()) {
                        getConfig().set(redemptionPath, isBlank(previousRequestId) ? null : previousRequestId);
                        if (!isBlank(usernamePath)) {
                            getConfig().set(usernamePath, isBlank(previousPlayerName) ? null : previousPlayerName);
                        }
                        return false;
                    }
                }
            }

            ConfigurationSection receipt = deliveryLedger.getConfigurationSection(path);
            Map<String, Object> savedReceipt = receipt == null
                    ? null
                    : new LinkedHashMap<>(receipt.getValues(false));
            deliveryLedger.set(path, null);
            if (persistDeliveryLedger()) {
                return true;
            }
            if (savedReceipt != null) {
                deliveryLedger.set(path, savedReceipt);
            }
            if (!isBlank(redemptionPath) && (!isBlank(previousRequestId) || !isBlank(previousPlayerName))) {
                getConfig().set(redemptionPath, isBlank(previousRequestId) ? null : previousRequestId);
                if (!isBlank(usernamePath)) {
                    getConfig().set(usernamePath, isBlank(previousPlayerName) ? null : previousPlayerName);
                }
                persistConfig();
            }
            return false;
        }
    }

    private boolean persistConfig() {
        Path temporaryFile = null;
        try {
            Files.createDirectories(getDataFolder().toPath());
            temporaryFile = Files.createTempFile(getDataFolder().toPath(), "gbc-config-", ".tmp");
            getConfig().save(temporaryFile.toFile());
            try (FileChannel channel = FileChannel.open(temporaryFile, StandardOpenOption.WRITE)) {
                channel.force(true);
            }
            Files.move(temporaryFile, new File(getDataFolder(), "config.yml").toPath(),
                    StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
            return true;
        } catch (IOException | UnsupportedOperationException exception) {
            getLogger().log(Level.SEVERE, "Could not atomically persist coupon state; reward delivery is paused to avoid losing the receipt.", exception);
            return false;
        } finally {
            if (temporaryFile != null) {
                try {
                    Files.deleteIfExists(temporaryFile);
                } catch (IOException exception) {
                    getLogger().log(Level.WARNING, "Could not remove a temporary config file.", exception);
                }
            }
        }
    }

    private boolean persistDeliveryLedger() {
        Path temporaryFile = null;
        try {
            Files.createDirectories(getDataFolder().toPath());
            temporaryFile = Files.createTempFile(getDataFolder().toPath(), "pending-deliveries-", ".tmp");
            deliveryLedger.save(temporaryFile.toFile());
            try (FileChannel channel = FileChannel.open(temporaryFile, StandardOpenOption.WRITE)) {
                channel.force(true);
            }
            Files.move(temporaryFile, deliveryLedgerFile.toPath(),
                    StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
            return true;
        } catch (IOException | UnsupportedOperationException exception) {
            getLogger().log(Level.SEVERE, "Could not atomically persist coupon reward ledger; reward delivery is paused.", exception);
            return false;
        } finally {
            if (temporaryFile != null) {
                try {
                    Files.deleteIfExists(temporaryFile);
                } catch (IOException exception) {
                    getLogger().log(Level.WARNING, "Could not remove a temporary coupon ledger file.", exception);
                }
            }
        }
    }

    private List<ItemStack> createItemStacks(String itemId, int amount) {
        if (isBlank(itemId) || amount < 1 || amount > maxItemAmount) {
            getLogger().warning("Invalid coupon reward: " + itemId + " x" + amount);
            return null;
        }

        String normalizedId = itemId.trim().toLowerCase(Locale.ROOT);
        Material material = Material.matchMaterial(normalizedId);
        if (material == null && normalizedId.contains(":")) {
            material = Material.matchMaterial(
                    normalizedId.substring(normalizedId.indexOf(':') + 1));
        }
        if (material == null || material == Material.AIR || !isItemMaterial(material)) {
            getLogger().warning("Unknown coupon item ID: " + itemId);
            return null;
        }
        int maxStackSize = Math.max(1, material.getMaxStackSize());
        List<ItemStack> stacks = new ArrayList<>();
        int remaining = amount;
        while (remaining > 0) {
            int stackAmount = Math.min(remaining, maxStackSize);
            stacks.add(new ItemStack(material, stackAmount));
            remaining -= stackAmount;
        }
        return stacks;
    }

    private boolean isItemMaterial(Material material) {
        try {
            return material.isItem();
        } catch (NoSuchMethodError ignored) {
            return material != Material.AIR;
        }
    }

    private PendingRequest getOrCreatePendingRequest(UUID playerId, String currentPlayerName, String couponCode) {
        synchronized (stateLock) {
            String requestPath = pendingRequestPath(playerId, couponCode);
            String usernamePath = pendingRequestUsernamePath(requestPath);
            String previousRequestId = getConfig().getString(requestPath, "").trim();
            String previousPlayerName = getConfig().getString(usernamePath, "").trim();
            String requestId = isBlank(previousRequestId) ? UUID.randomUUID().toString() : previousRequestId;
            String playerName = isBlank(previousPlayerName) ? currentPlayerName : previousPlayerName;
            getConfig().set(requestPath, requestId);
            getConfig().set(usernamePath, playerName);
            if (!persistConfig()) {
                getConfig().set(requestPath, isBlank(previousRequestId) ? null : previousRequestId);
                getConfig().set(usernamePath, isBlank(previousPlayerName) ? null : previousPlayerName);
                return new PendingRequest("", "");
            }
            return new PendingRequest(requestId, playerName);
        }
    }

    private void clearPendingRequestPath(String path) {
        synchronized (stateLock) {
            getConfig().set(path, null);
            getConfig().set(pendingRequestUsernamePath(path), null);
            persistConfig();
        }
    }

    private String pendingRequestPath(UUID playerId, String couponCode) {
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(couponCode.trim().toUpperCase(Locale.ROOT).getBytes(StandardCharsets.UTF_8));
            StringBuilder key = new StringBuilder();
            for (byte value : digest) {
                key.append(String.format(Locale.ROOT, "%02x", value & 0xff));
            }
            return "pending-redemptions." + playerId + "." + key;
        } catch (NoSuchAlgorithmException exception) {
            throw new IllegalStateException("SHA-256 is unavailable.", exception);
        }
    }

    private String pendingRequestUsernamePath(String requestPath) {
        String prefix = "pending-redemptions.";
        if (!requestPath.startsWith(prefix)) {
            return "";
        }
        return "pending-redemption-usernames." + requestPath.substring(prefix.length());
    }

    // ==================== 统一 HTTP 通信与版本检测 ====================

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
            connection.setRequestProperty(HEADER_PLUGIN_VERSION, pluginVersion);
            connection.setRequestProperty(HEADER_PLUGIN_PROTOCOL, String.valueOf(PLUGIN_PROTOCOL_VERSION));

            if (!isBlank(loginAttemptId)) {
                connection.setRequestProperty("X-Login-Attempt-ID", loginAttemptId);
            }
            if (!isBlank(requestId)) {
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
            // 仅在发生 I/O 异常时主动断开连接；正常响应读尽并关闭流即可交由 JVM KeepAliveCache 复用长连接。
            if (connection != null) {
                connection.disconnect();
            }
            throw ex;
        }
    }

    private void inspectServerVersionHeaders(HttpURLConnection connection) {
        String upgradeRequired = connection.getHeaderField(HEADER_UPGRADE_REQUIRED);
        if (isBlank(upgradeRequired) || !"true".equalsIgnoreCase(upgradeRequired.trim())) {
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
        getLogger().warning("[版本兼容性提示] 服务端返回升级建议 (" + upgradeRequired + ")"
                + "：当前插件 GBCPlugin v" + pluginVersion + " (protocol " + PLUGIN_PROTOCOL_VERSION + ")"
                + "，服务端协议=" + (serverProto == null ? "unknown" : serverProto)
                + "，最低兼容协议=" + (serverMinProto == null ? "unknown" : serverMinProto)
                + (isBlank(upgradeMessage) ? "" : "；说明：" + upgradeMessage));
    }

    private String readBody(InputStream stream, int maxBytes) throws IOException {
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

    private boolean isRetryableStatus(int statusCode) {
        return statusCode == 408 || statusCode == 425 || statusCode == 429 || statusCode >= 500;
    }

    private URI resolveEndpoint(String relativePath) {
        String base = apiBase.toString();
        while (base.endsWith("/")) {
            base = base.substring(0, base.length() - 1);
        }
        String suffix = relativePath.startsWith("/") ? relativePath : "/" + relativePath;
        return URI.create(base + suffix);
    }

    private URI validateApiUrl(String value) {
        try {
            String trimmed = value == null ? "" : value.trim();
            while (trimmed.endsWith("/")) {
                trimmed = trimmed.substring(0, trimmed.length() - 1);
            }
            if (trimmed.isEmpty()) {
                throw new IllegalArgumentException("api-url 不能为空。");
            }
            URI uri = URI.create(trimmed);
            String scheme = uri.getScheme();
            String host = uri.getHost();
            if (host == null || host.trim().isEmpty() || uri.getUserInfo() != null || uri.getQuery() != null || uri.getFragment() != null) {
                throw new IllegalArgumentException("api-url 配置不合法。");
            }
            String path = uri.getPath();
            if (path != null && (path.contains("..") || path.contains("\\"))) {
                throw new IllegalArgumentException("api-url 路径不能包含 .. 或反斜杠。");
            }
            if (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme)) {
                throw new IllegalArgumentException("api-url 只支持 HTTP 或 HTTPS。");
            }

            String addressText = host;
            if (addressText.startsWith("[") && addressText.endsWith("]")) {
                addressText = addressText.substring(1, addressText.length() - 1);
            }
            if ("localhost".equalsIgnoreCase(addressText)) {
                return uri;
            }
            if (isIPv4Literal(addressText) || isIPv6Literal(addressText)) {
                InetAddress address = InetAddress.getByName(addressText);
                if (isPrivateAddress(address)) {
                    return uri;
                }
                if (!"https".equalsIgnoreCase(scheme)) {
                    throw new IllegalArgumentException("公网 IP 模式的 api-url 必须使用 HTTPS。");
                }
                return uri;
            }
            if (!"https".equalsIgnoreCase(scheme)) {
                throw new IllegalArgumentException("跨网/域名模式的 api-url 必须使用 HTTPS（例如 https://your-domain.com/plugin-api）。");
            }
            return uri;
        } catch (UnknownHostException exception) {
            throw new IllegalArgumentException("GBCPlugin api-url 地址无法解析。", exception);
        }
    }

    private boolean isIPv4Literal(String value) {
        String[] octets = value.split("\\.", -1);
        if (octets.length != 4) {
            return false;
        }
        for (String octet : octets) {
            if (octet.isEmpty() || (octet.length() > 1 && octet.startsWith("0"))) {
                return false;
            }
            try {
                int parsed = Integer.parseInt(octet);
                if (parsed < 0 || parsed > 255) {
                    return false;
                }
            } catch (NumberFormatException exception) {
                return false;
            }
        }
        return true;
    }

    private boolean isIPv6Literal(String value) {
        if (value.indexOf(':') < 0 || !value.matches("[0-9a-fA-F:]+")) {
            return false;
        }
        int compression = value.indexOf("::");
        if (compression >= 0 && value.indexOf("::", compression + 1) >= 0) {
            return false;
        }
        String[] groups = value.split(":", -1);
        int groupCount = 0;
        for (String group : groups) {
            if (group.isEmpty()) {
                continue;
            }
            if (group.length() > 4) {
                return false;
            }
            groupCount++;
        }
        if (compression < 0) {
            return groups.length == 8 && groupCount == 8;
        }
        return groupCount < 8;
    }

    private boolean isPrivateAddress(InetAddress address) {
        if (address.isLoopbackAddress() || address.isLinkLocalAddress()) {
            return true;
        }
        byte[] bytes = address.getAddress();
        if (bytes.length == 4) {
            int first = bytes[0] & 0xff;
            int second = bytes[1] & 0xff;
            return first == 10
                    || (first == 172 && second >= 16 && second <= 31)
                    || (first == 192 && second == 168);
        }
        if (bytes.length == 16) {
            return (bytes[0] & 0xfe) == 0xfc;
        }
        return false;
    }

    private boolean isPlaceholderToken(String token) {
        return "DEFAULT_TOKEN".equalsIgnoreCase(token)
                || "CHANGE_ME".equalsIgnoreCase(token);
    }

    private static boolean isBlank(String value) {
        return value == null || value.trim().isEmpty();
    }

    // ==================== Bukkit / Spigot / Paper / Folia 调度兼容层 ====================

    private void initSchedulerCompat() {
        if (foliaChecked) {
            return;
        }
        try {
            Class.forName("io.papermc.paper.threadedregions.RegionizedServer");
            getAsyncSchedulerMethod = Bukkit.class.getMethod("getAsyncScheduler");
            Object asyncScheduler = getAsyncSchedulerMethod.invoke(null);
            asyncRunNowMethod = asyncScheduler.getClass().getMethod("runNow", Plugin.class, Consumer.class);

            getGlobalRegionSchedulerMethod = Bukkit.class.getMethod("getGlobalRegionScheduler");
            Object globalScheduler = getGlobalRegionSchedulerMethod.invoke(null);
            globalExecuteMethod = globalScheduler.getClass().getMethod("execute", Plugin.class, Runnable.class);
            globalRunAtFixedRateMethod = globalScheduler.getClass().getMethod(
                    "runAtFixedRate", Plugin.class, Consumer.class, long.class, long.class);

            getEntitySchedulerMethod = Entity.class.getMethod("getScheduler");
            Class<?> entitySchedulerClass = getEntitySchedulerMethod.getReturnType();
            entityRunMethod = entitySchedulerClass.getMethod("run", Plugin.class, Consumer.class, Runnable.class);
            foliaServer = true;
        } catch (Throwable ignored) {
            foliaServer = false;
        } finally {
            foliaChecked = true;
        }
    }

    private void runAsync(Runnable task) {
        if (foliaServer) {
            try {
                Object scheduler = getAsyncSchedulerMethod.invoke(null);
                asyncRunNowMethod.invoke(scheduler, this, asTaskConsumer(task));
                return;
            } catch (Throwable ignored) {
                // 回退至标准 Bukkit 调度器
            }
        }
        Bukkit.getScheduler().runTaskAsynchronously(this, task);
    }

    private void runSync(Runnable task) {
        if (foliaServer) {
            try {
                Object scheduler = getGlobalRegionSchedulerMethod.invoke(null);
                globalExecuteMethod.invoke(scheduler, this, task);
                return;
            } catch (Throwable ignored) {
                // 回退至标准 Bukkit 调度器
            }
        }
        Bukkit.getScheduler().runTask(this, task);
    }

    private void runPlayerTask(Player player, Runnable task) {
        if (foliaServer && player != null) {
            try {
                Object scheduler = getEntitySchedulerMethod.invoke(player);
                entityRunMethod.invoke(scheduler, this, asTaskConsumer(task), null);
                return;
            } catch (Throwable ignored) {
                // 回退至标准 Bukkit 调度器
            }
        }
        Bukkit.getScheduler().runTask(this, task);
    }

    private Object runSyncTimer(Runnable task, long delayTicks, long periodTicks) {
        if (foliaServer) {
            try {
                Object scheduler = getGlobalRegionSchedulerMethod.invoke(null);
                return globalRunAtFixedRateMethod.invoke(
                        scheduler, this, asTaskConsumer(task), Math.max(1L, delayTicks), Math.max(1L, periodTicks));
            } catch (Throwable ignored) {
                // 回退至标准 Bukkit 调度器
            }
        }
        return Bukkit.getScheduler().runTaskTimer(this, task, delayTicks, periodTicks);
    }

    private static Consumer<Object> asTaskConsumer(final Runnable task) {
        return new Consumer<Object>() {
            @Override
            public void accept(Object ignored) {
                task.run();
            }
        };
    }

    // ==================== 内部数据结构 ====================

    private static final class HttpResult {
        private final int statusCode;
        private final String body;

        private HttpResult(int statusCode, String body) {
            this.statusCode = statusCode;
            this.body = body;
        }
    }

    private static final class PendingLogin {
        private final String playerName;
        private final String attemptId;
        private final long expiresAt;

        private PendingLogin(String playerName, String attemptId, long expiresAt) {
            this.playerName = playerName;
            this.attemptId = attemptId;
            this.expiresAt = expiresAt;
        }
    }

    private static final class OnlinePlayer {
        private final UUID playerId;
        private final String name;

        private OnlinePlayer(UUID playerId, String name) {
            this.playerId = playerId;
            this.name = name;
        }
    }

    private static final class ItemReward {
        private final String itemId;
        private final int amount;

        private ItemReward(String itemId, int amount) {
            this.itemId = itemId;
            this.amount = amount;
        }
    }

    private static final class PendingRequest {
        private final String requestId;
        private final String playerName;

        private PendingRequest(String requestId, String playerName) {
            this.requestId = requestId;
            this.playerName = playerName;
        }
    }

    private static final class CouponResponse {
        private final boolean success;
        private final String message;
        private final List<ItemReward> rewards;
        private final boolean retryable;

        private CouponResponse(boolean success, String message, List<ItemReward> rewards, boolean retryable) {
            this.success = success;
            this.message = message;
            this.rewards = rewards;
            this.retryable = retryable;
        }

        private static CouponResponse success(List<ItemReward> rewards) {
            return new CouponResponse(true, "", rewards, false);
        }

        private static CouponResponse failure(String message, boolean retryable) {
            return new CouponResponse(false, message, Collections.<ItemReward>emptyList(), retryable);
        }
    }
}
