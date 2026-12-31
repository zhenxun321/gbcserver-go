package com.gbc.plugin.core;

import java.nio.file.Path;
import java.util.List;
import java.util.UUID;

/**
 * 平台适配接口：由 Bukkit / Legacy Bukkit / Sponge API 7 / 8 / 14 各自实现。
 */
public interface GBCPlatform {
    String getPluginVersion();

    String getServerVersion();

    Path getDataDir();

    GBCModels.ConfigValues loadConfig();

    void logInfo(String message);

    void logWarning(String message);

    void logSevere(String message, Throwable error);

    void runAsync(Runnable task);

    void runSync(Runnable task);

    void runPlayerTask(UUID playerId, Runnable task);

    /**
     * 按秒调度周期任务，返回用于取消该任务的 Runnable。
     */
    Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds);

    boolean isPlayerOnline(UUID playerId);

    List<GBCModels.OnlinePlayer> getOnlinePlayers();

    void sendPlayerMessage(UUID playerId, String message);

    void kickPlayer(UUID playerId, String reason);

    List<String> collectServerItemIds();

    /**
     * 强制关闭 Minecraft 原版白名单，交由 GBCPlugin 统一接管。
     * 返回 true 表示原版白名单原本处于开启状态且已成功关闭；返回 false 表示原本未开启或无需变更。
     */
    boolean disableVanillaWhitelist();

    /**
     * 将奖励列表发放到玩家背包（溢出掉落并保存玩家数据）。
     * 全部校验通过并成功发放返回 true；遇到无效物品返回 false（保留账本待修复后重试）。
     */
    boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards);
}
