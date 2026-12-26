package com.gbc.plugin.core;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.IOException;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.UUID;

/**
 * 原子持久化兑换幂等请求与待发物品账本（pending-deliveries.json）。
 * 使用临时文件 + fsync + ATOMIC_MOVE 避免服务器异常断电丢失玩家待领物品。
 */
public final class GBCDeliveryLedger {
    private static final String FILE_NAME = "pending-deliveries.json";
    private final Path dataDir;
    private final Path ledgerFile;
    private final Object lock = new Object();
    private JSONObject root;

    public static final class PendingRequest {
        public final String requestId;
        public final String playerName;
        public final String redemptionKey;

        public PendingRequest(String requestId, String playerName, String redemptionKey) {
            this.requestId = requestId;
            this.playerName = playerName;
            this.redemptionKey = redemptionKey;
        }
    }

    public static final class PendingReceipt {
        public final String requestId;
        public final String playerName;
        public final String redemptionKey;
        public final List<GBCModels.ItemReward> rewards;

        public PendingReceipt(String requestId, String playerName, String redemptionKey, List<GBCModels.ItemReward> rewards) {
            this.requestId = requestId;
            this.playerName = playerName;
            this.redemptionKey = redemptionKey;
            this.rewards = rewards;
        }
    }

    public GBCDeliveryLedger(Path dataDir) {
        this.dataDir = dataDir;
        this.ledgerFile = dataDir.resolve(FILE_NAME);
        this.root = loadOrCreate();
    }

    private JSONObject loadOrCreate() {
        synchronized (lock) {
            try {
                if (Files.isRegularFile(ledgerFile)) {
                    String content = new String(Files.readAllBytes(ledgerFile), StandardCharsets.UTF_8).trim();
                    if (!content.isEmpty()) {
                        JSONObject parsed = new JSONObject(content);
                        ensureSections(parsed);
                        return parsed;
                    }
                }
            } catch (Exception ignored) {
                // 若损坏则从空账本起步，避免阻断插件启动
            }
            JSONObject fresh = new JSONObject();
            ensureSections(fresh);
            return fresh;
        }
    }

    private static void ensureSections(JSONObject obj) {
        if (obj.optJSONObject("pendingRedemptions") == null) {
            obj.put("pendingRedemptions", new JSONObject());
        }
        if (obj.optJSONObject("pendingDeliveries") == null) {
            obj.put("pendingDeliveries", new JSONObject());
        }
    }

    public PendingRequest getOrCreatePendingRequest(UUID playerId, String currentPlayerName, String couponCode) {
        synchronized (lock) {
            String key = redemptionKey(playerId, couponCode);
            JSONObject redemptions = root.getJSONObject("pendingRedemptions");
            JSONObject existing = redemptions.optJSONObject(key);
            if (existing != null && !GBCUrlValidator.isBlank(existing.optString("requestId", ""))) {
                String reqId = existing.optString("requestId", "").trim();
                String storedName = existing.optString("playerName", "").trim();
                return new PendingRequest(reqId, GBCUrlValidator.isBlank(storedName) ? currentPlayerName : storedName, key);
            }
            String reqId = UUID.randomUUID().toString();
            JSONObject entry = new JSONObject()
                    .put("requestId", reqId)
                    .put("playerName", currentPlayerName);
            redemptions.put(key, entry);
            if (!persistLocked()) {
                redemptions.remove(key);
                return new PendingRequest("", "", key);
            }
            return new PendingRequest(reqId, currentPlayerName, key);
        }
    }

    public void clearPendingRequest(String redemptionKey) {
        if (GBCUrlValidator.isBlank(redemptionKey)) {
            return;
        }
        synchronized (lock) {
            JSONObject redemptions = root.getJSONObject("pendingRedemptions");
            if (redemptions.has(redemptionKey)) {
                redemptions.remove(redemptionKey);
                persistLocked();
            }
        }
    }

    public boolean savePendingDelivery(UUID playerId, String playerName, String requestId,
                                       String redemptionKey, List<GBCModels.ItemReward> rewards) {
        synchronized (lock) {
            JSONObject deliveries = root.getJSONObject("pendingDeliveries");
            String pid = playerId.toString();
            JSONObject playerMap = deliveries.optJSONObject(pid);
            boolean createdPlayerMap = false;
            if (playerMap == null) {
                playerMap = new JSONObject();
                deliveries.put(pid, playerMap);
                createdPlayerMap = true;
            }
            JSONArray items = new JSONArray();
            for (GBCModels.ItemReward reward : rewards) {
                items.put(new JSONObject()
                        .put("itemId", reward.itemId)
                        .put("amount", reward.amount));
            }
            JSONObject receipt = new JSONObject()
                    .put("playerName", playerName)
                    .put("redemptionKey", redemptionKey == null ? "" : redemptionKey)
                    .put("items", items);
            playerMap.put(requestId, receipt);
            if (persistLocked()) {
                return true;
            }
            playerMap.remove(requestId);
            if (createdPlayerMap && playerMap.length() == 0) {
                deliveries.remove(pid);
            }
            return false;
        }
    }

    public boolean hasPendingDeliveries(UUID playerId) {
        synchronized (lock) {
            JSONObject deliveries = root.getJSONObject("pendingDeliveries");
            JSONObject playerMap = deliveries.optJSONObject(playerId.toString());
            return playerMap != null && playerMap.length() > 0;
        }
    }

    public List<PendingReceipt> listPendingDeliveries(UUID playerId) {
        synchronized (lock) {
            JSONObject deliveries = root.getJSONObject("pendingDeliveries");
            JSONObject playerMap = deliveries.optJSONObject(playerId.toString());
            if (playerMap == null || playerMap.length() == 0) {
                return Collections.emptyList();
            }
            List<PendingReceipt> receipts = new ArrayList<>();
            for (String requestId : playerMap.keySet()) {
                JSONObject obj = playerMap.optJSONObject(requestId);
                if (obj == null) {
                    continue;
                }
                List<GBCModels.ItemReward> rewards = new ArrayList<>();
                JSONArray items = obj.optJSONArray("items");
                if (items != null) {
                    for (int i = 0; i < items.length(); i++) {
                        JSONObject item = items.optJSONObject(i);
                        if (item == null) {
                            continue;
                        }
                        String itemId = item.optString("itemId", "");
                        int amount = item.optInt("amount", 0);
                        if (!GBCUrlValidator.isBlank(itemId) && amount > 0) {
                            rewards.add(new GBCModels.ItemReward(itemId, amount));
                        }
                    }
                }
                receipts.add(new PendingReceipt(
                        requestId,
                        obj.optString("playerName", ""),
                        obj.optString("redemptionKey", ""),
                        rewards
                ));
            }
            return receipts;
        }
    }

    public boolean finalizeDeliveredReceipt(UUID playerId, String requestId, String redemptionKey) {
        synchronized (lock) {
            JSONObject deliveries = root.getJSONObject("pendingDeliveries");
            JSONObject redemptions = root.getJSONObject("pendingRedemptions");
            String pid = playerId.toString();
            JSONObject playerMap = deliveries.optJSONObject(pid);
            JSONObject prevReceipt = playerMap == null ? null : playerMap.optJSONObject(requestId);
            JSONObject prevRedemption = GBCUrlValidator.isBlank(redemptionKey) ? null : redemptions.optJSONObject(redemptionKey);

            if (playerMap != null) {
                playerMap.remove(requestId);
                if (playerMap.length() == 0) {
                    deliveries.remove(pid);
                }
            }
            if (!GBCUrlValidator.isBlank(redemptionKey)) {
                redemptions.remove(redemptionKey);
            }

            if (persistLocked()) {
                return true;
            }

            // 回滚内存态
            if (prevReceipt != null) {
                JSONObject restored = deliveries.optJSONObject(pid);
                if (restored == null) {
                    restored = new JSONObject();
                    deliveries.put(pid, restored);
                }
                restored.put(requestId, prevReceipt);
            }
            if (prevRedemption != null) {
                redemptions.put(redemptionKey, prevRedemption);
            }
            return false;
        }
    }

    private boolean persistLocked() {
        Path tempFile = null;
        try {
            Files.createDirectories(dataDir);
            tempFile = Files.createTempFile(dataDir, "pending-deliveries-", ".tmp");
            byte[] payload = root.toString(2).getBytes(StandardCharsets.UTF_8);
            Files.write(tempFile, payload);
            try (FileChannel channel = FileChannel.open(tempFile, StandardOpenOption.WRITE)) {
                channel.force(true);
            }
            try {
                Files.move(tempFile, ledgerFile, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
            } catch (AtomicMoveNotSupportedException ignored) {
                Files.move(tempFile, ledgerFile, StandardCopyOption.REPLACE_EXISTING);
            }
            return true;
        } catch (IOException | RuntimeException ignored) {
            return false;
        } finally {
            if (tempFile != null) {
                try {
                    Files.deleteIfExists(tempFile);
                } catch (IOException ignored) {
                    // ignore cleanup error
                }
            }
        }
    }

    private static String redemptionKey(UUID playerId, String couponCode) {
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(couponCode.trim().toUpperCase(Locale.ROOT).getBytes(StandardCharsets.UTF_8));
            StringBuilder hex = new StringBuilder();
            for (byte b : digest) {
                hex.append(String.format(Locale.ROOT, "%02x", b & 0xff));
            }
            return playerId + ":" + hex;
        } catch (NoSuchAlgorithmException exception) {
            throw new IllegalStateException("SHA-256 is unavailable.", exception);
        }
    }
}
