package com.gbc.plugin.core;

import java.util.Collections;
import java.util.List;
import java.util.UUID;

/**
 * 跨平台（Bukkit / Legacy Bukkit / Sponge）共享的数据模型。
 */
public final class GBCModels {
    private GBCModels() {
    }

    public static final class ConfigValues {
        public final boolean whitelistEnabled;
        public final boolean couponEnabled;
        public final String apiUrl;
        public final String pluginToken;
        public final long requestTimeoutSeconds;
        public final int maxItemAmount;
        public final long heartbeatIntervalSeconds;

        public ConfigValues(boolean whitelistEnabled,
                            boolean couponEnabled,
                            String apiUrl,
                            String pluginToken,
                            long requestTimeoutSeconds,
                            int maxItemAmount,
                            long heartbeatIntervalSeconds) {
            this.whitelistEnabled = whitelistEnabled;
            this.couponEnabled = couponEnabled;
            this.apiUrl = apiUrl;
            this.pluginToken = pluginToken;
            this.requestTimeoutSeconds = requestTimeoutSeconds;
            this.maxItemAmount = maxItemAmount;
            this.heartbeatIntervalSeconds = heartbeatIntervalSeconds;
        }
    }

    public static final class OnlinePlayer {
        public final UUID playerId;
        public final String name;

        public OnlinePlayer(UUID playerId, String name) {
            this.playerId = playerId;
            this.name = name;
        }
    }

    public static final class ItemReward {
        public final String itemId;
        public final int amount;

        public ItemReward(String itemId, int amount) {
            this.itemId = itemId;
            this.amount = amount;
        }
    }

    public static final class PreLoginDecision {
        public final boolean allowed;
        public final String denyMessage;

        private PreLoginDecision(boolean allowed, String denyMessage) {
            this.allowed = allowed;
            this.denyMessage = denyMessage;
        }

        public static PreLoginDecision allow() {
            return new PreLoginDecision(true, "");
        }

        public static PreLoginDecision deny(String message) {
            return new PreLoginDecision(false, message == null ? "白名单服务不可用，请稍后重试。" : message);
        }
    }

    public static final class CouponResponse {
        public final boolean success;
        public final String message;
        public final List<ItemReward> rewards;
        public final boolean retryable;

        private CouponResponse(boolean success, String message, List<ItemReward> rewards, boolean retryable) {
            this.success = success;
            this.message = message;
            this.rewards = rewards;
            this.retryable = retryable;
        }

        public static CouponResponse success(List<ItemReward> rewards) {
            return new CouponResponse(true, "", rewards, false);
        }

        public static CouponResponse failure(String message, boolean retryable) {
            return new CouponResponse(false, message, Collections.<ItemReward>emptyList(), retryable);
        }
    }
}
