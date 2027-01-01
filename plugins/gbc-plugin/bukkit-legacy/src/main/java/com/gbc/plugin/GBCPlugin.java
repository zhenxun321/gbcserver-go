package com.gbc.plugin;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.core.GBCModels;
import com.gbc.plugin.core.GBCPlatform;
import com.gbc.plugin.core.GBCUrlValidator;
import org.bukkit.Bukkit;
import org.bukkit.Material;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.command.PluginCommand;
import org.bukkit.configuration.file.FileConfiguration;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.EventPriority;
import org.bukkit.event.Listener;
import org.bukkit.event.player.AsyncPlayerPreLoginEvent;
import org.bukkit.event.player.PlayerCommandPreprocessEvent;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.PlayerLoginEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.event.server.ServerCommandEvent;
import org.bukkit.inventory.ItemStack;
import org.bukkit.plugin.java.JavaPlugin;
import org.bukkit.scheduler.BukkitTask;

import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.logging.Level;

/**
 * GBCPlugin 低版本 Bukkit 家族发行版（Bukkit / Spigot / Paper，MC 1.8.8 – 1.12.2）。
 * 支持扁平化前的材质名称及可选耐久子 ID 格式（例如 WOOL:14、INK_SACK:4、minecraft:diamond）。
 */
public final class GBCPlugin extends JavaPlugin implements Listener, GBCPlatform {
    private GBCEngine engine;
    private String pluginVersion = "1.1.2";

    @Override
    public void onEnable() {
        saveDefaultConfig();
        reloadConfig();
        pluginVersion = getDescription().getVersion();

        engine = new GBCEngine(this);
        String error = engine.start();
        if (error != null) {
            getLogger().severe(error);
            getServer().getPluginManager().disablePlugin(this);
            return;
        }

        PluginCommand couponCommand = getCommand("coupon");
        if (couponCommand != null) {
            couponCommand.setExecutor(this);
        } else if (engine.isCouponEnabled()) {
            getLogger().severe("plugin.yml 中缺少 coupon 命令定义。");
            getServer().getPluginManager().disablePlugin(this);
            return;
        }

        PluginCommand gbcCommand = getCommand("gbc");
        if (gbcCommand != null) {
            gbcCommand.setExecutor(this);
        }

        getServer().getPluginManager().registerEvents(this, this);
    }

    @Override
    public void onDisable() {
        if (engine != null) {
            engine.stop();
        }
    }

    @EventHandler(priority = EventPriority.LOWEST)
    public void onAsyncPreLogin(AsyncPlayerPreLoginEvent event) {
        if (engine == null) {
            return;
        }
        GBCModels.PreLoginDecision decision = engine.onPreLogin(event.getUniqueId(), event.getName(), event.isAsynchronous());
        if (!decision.allowed) {
            event.disallow(AsyncPlayerPreLoginEvent.Result.KICK_OTHER, decision.denyMessage);
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST)
    public void onPlayerLogin(PlayerLoginEvent event) {
        if (engine != null
                && event.getResult() == PlayerLoginEvent.Result.KICK_WHITELIST
                && engine.hasValidPendingLogin(event.getPlayer().getUniqueId())) {
            event.allow();
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    public void onPlayerCommandPreprocess(PlayerCommandPreprocessEvent event) {
        if (engine != null && engine.isManagedVanillaWhitelistCommand(event.getMessage())) {
            event.setCancelled(true);
            event.getPlayer().sendMessage(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE);
        }
    }

    @EventHandler(priority = EventPriority.HIGHEST, ignoreCancelled = true)
    public void onServerCommand(ServerCommandEvent event) {
        if (engine != null && engine.isManagedVanillaWhitelistCommand(event.getCommand())) {
            event.setCancelled(true);
            event.getSender().sendMessage(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE);
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onPlayerJoin(PlayerJoinEvent event) {
        if (engine != null) {
            Player player = event.getPlayer();
            engine.onPlayerJoin(player.getUniqueId(), player.getName());
        }
    }

    @EventHandler(priority = EventPriority.MONITOR)
    public void onPlayerQuit(PlayerQuitEvent event) {
        if (engine != null) {
            Player player = event.getPlayer();
            engine.onPlayerQuit(player.getUniqueId(), player.getName());
        }
    }

    @Override
    public boolean onCommand(CommandSender sender, Command command, String label, String[] args) {
        if ("gbc".equalsIgnoreCase(command.getName())) {
            if (!sender.hasPermission("gbc.admin")) {
                sender.sendMessage("You do not have permission to run this command.");
                return true;
            }
            if (args.length != 1 || !"reload".equalsIgnoreCase(args[0])) {
                sender.sendMessage("Usage: /gbc reload");
                return true;
            }
            reloadConfig();
            sender.sendMessage(engine.reload());
            return true;
        }
        if (!(sender instanceof Player)) {
            sender.sendMessage("Only players can use this command.");
            return true;
        }
        Player player = (Player) sender;
        if (args.length != 1 || GBCUrlValidator.isBlank(args[0])) {
            player.sendMessage("Usage: /coupon <code>");
            return true;
        }
        engine.handleCouponCommand(player.getUniqueId(), player.getName(), args[0]);
        return true;
    }

    // ==================== GBCPlatform 实现 ====================

    @Override
    public String getPluginVersion() {
        return pluginVersion;
    }

    @Override
    public String getServerVersion() {
        return getServer().getVersion();
    }

    @Override
    public Path getDataDir() {
        return getDataFolder().toPath();
    }

    @Override
    public GBCModels.ConfigValues loadConfig() {
        FileConfiguration config = getConfig();
        return new GBCModels.ConfigValues(
                config.getBoolean("modules.whitelist.enabled", true),
                config.getBoolean("modules.coupon.enabled", true),
                config.getString("api-url", "http://127.0.0.1:18094"),
                config.getString("plugin-token", ""),
                config.getLong("request-timeout-seconds", 3L),
                config.getInt("modules.coupon.max-item-amount", 2304),
                config.getLong("modules.whitelist.heartbeat-interval-seconds", 30L)
        );
    }

    @Override
    public void logInfo(String message) {
        getLogger().info(message);
    }

    @Override
    public void logWarning(String message) {
        getLogger().warning(message);
    }

    @Override
    public void logSevere(String message, Throwable error) {
        if (error != null) {
            getLogger().log(Level.SEVERE, message, error);
        } else {
            getLogger().severe(message);
        }
    }

    @Override
    public void runAsync(Runnable task) {
        Bukkit.getScheduler().runTaskAsynchronously(this, task);
    }

    @Override
    public void runSync(Runnable task) {
        Bukkit.getScheduler().runTask(this, task);
    }

    @Override
    public void runPlayerTask(UUID playerId, Runnable task) {
        Bukkit.getScheduler().runTask(this, task);
    }

    @Override
    public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
        long delayTicks = Math.max(1L, delaySeconds * 20L);
        long periodTicks = Math.max(1L, periodSeconds * 20L);
        final BukkitTask handle = Bukkit.getScheduler().runTaskTimer(this, task, delayTicks, periodTicks);
        return () -> {
            if (handle != null) {
                handle.cancel();
            }
        };
    }

    @Override
    public boolean isPlayerOnline(UUID playerId) {
        Player player = Bukkit.getPlayer(playerId);
        return player != null && player.isOnline();
    }

    @Override
    public List<GBCModels.OnlinePlayer> getOnlinePlayers() {
        List<GBCModels.OnlinePlayer> list = new ArrayList<>();
        for (Player player : Bukkit.getOnlinePlayers()) {
            list.add(new GBCModels.OnlinePlayer(player.getUniqueId(), player.getName()));
        }
        return list;
    }

    @Override
    public void sendPlayerMessage(UUID playerId, String message) {
        Player player = Bukkit.getPlayer(playerId);
        if (player != null && player.isOnline()) {
            player.sendMessage(message);
        }
    }

    @Override
    public void kickPlayer(UUID playerId, String reason) {
        Player player = Bukkit.getPlayer(playerId);
        if (player != null) {
            player.kickPlayer(reason);
        }
    }

    @Override
    public List<String> collectServerItemIds() {
        Set<String> items = new LinkedHashSet<>();
        for (Material material : Material.values()) {
            if (material == null || material == Material.AIR) {
                continue;
            }
            items.add("minecraft:" + material.name().toLowerCase(Locale.ROOT));
        }
        return new ArrayList<>(items);
    }

    @Override
    public boolean disableVanillaWhitelist() {
        if (!Bukkit.hasWhitelist()) {
            return false;
        }
        Bukkit.setWhitelist(false);
        return true;
    }

    @Override
    public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) {
        Player player = Bukkit.getPlayer(playerId);
        if (player == null || !player.isOnline()) {
            return false;
        }
        List<ItemStack> preparedItems = new ArrayList<>();
        for (GBCModels.ItemReward reward : rewards) {
            List<ItemStack> stacks = createItemStacks(reward.itemId, reward.amount);
            if (stacks == null || stacks.isEmpty()) {
                player.sendMessage("Coupon rewards contain an invalid item. The receipt is kept for retry after the item configuration is fixed.");
                return false;
            }
            preparedItems.addAll(stacks);
        }
        for (ItemStack stack : preparedItems) {
            Map<Integer, ItemStack> leftovers = player.getInventory().addItem(stack);
            for (ItemStack leftover : leftovers.values()) {
                player.getWorld().dropItemNaturally(player.getLocation(), leftover);
            }
        }
        player.saveData();
        return true;
    }

    private List<ItemStack> createItemStacks(String itemId, int amount) {
        if (GBCUrlValidator.isBlank(itemId) || amount < 1 || amount > engine.getMaxItemAmount()) {
            getLogger().warning("Invalid coupon reward: " + itemId + " x" + amount);
            return null;
        }
        String raw = itemId.trim();
        short data = 0;
        String materialPart = raw;
        if (materialPart.toLowerCase(Locale.ROOT).startsWith("minecraft:")) {
            materialPart = materialPart.substring("minecraft:".length());
        }
        int colon = materialPart.lastIndexOf(':');
        if (colon > 0) {
            String suffix = materialPart.substring(colon + 1).trim();
            try {
                data = Short.parseShort(suffix);
                materialPart = materialPart.substring(0, colon);
            } catch (NumberFormatException ignored) {
                // 非数字后缀则整体作为材质名尝试
            }
        }

        Material material = Material.matchMaterial(materialPart);
        if (material == null) {
            material = Material.matchMaterial(materialPart.toUpperCase(Locale.ROOT));
        }
        if (material == null || material == Material.AIR) {
            getLogger().warning("Unknown legacy coupon item ID: " + itemId);
            return null;
        }
        int maxStackSize = Math.max(1, material.getMaxStackSize());
        List<ItemStack> stacks = new ArrayList<>();
        int remaining = amount;
        while (remaining > 0) {
            int stackAmount = Math.min(remaining, maxStackSize);
            if (data != 0) {
                stacks.add(new ItemStack(material, stackAmount, data));
            } else {
                stacks.add(new ItemStack(material, stackAmount));
            }
            remaining -= stackAmount;
        }
        return stacks;
    }
}
