package com.gbc.plugin;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.core.GBCModels;
import com.gbc.plugin.core.GBCPlatform;
import com.gbc.plugin.core.GBCUrlValidator;
import org.bukkit.Bukkit;
import org.bukkit.Material;
import org.bukkit.NamespacedKey;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.command.PluginCommand;
import org.bukkit.configuration.file.FileConfiguration;
import org.bukkit.entity.Entity;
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
import org.bukkit.plugin.Plugin;
import org.bukkit.plugin.java.JavaPlugin;

import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.function.Consumer;
import java.util.logging.Level;

/**
 * GBCPlugin 现代 Bukkit 家族发行版（Bukkit / Spigot / Paper / Purpur / Leaves / Folia，MC 1.13 – 26.4.1）。
 */
public final class GBCPlugin extends JavaPlugin implements Listener, GBCPlatform {
    private GBCEngine engine;
    private String pluginVersion = "1.1.2";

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
        // 1.20.5+ / 26.x 优先通过反射读取 Registry.MATERIAL，兼容未来 Material 枚举变动
        try {
            Class<?> registryClass = Class.forName("org.bukkit.Registry");
            Field materialField = registryClass.getField("MATERIAL");
            Object materialRegistry = materialField.get(null);
            if (materialRegistry instanceof Iterable) {
                for (Object entry : (Iterable<?>) materialRegistry) {
                    if (entry instanceof Material) {
                        addMaterialItemId(items, (Material) entry);
                    }
                }
            }
        } catch (Throwable ignored) {
            // 1.13–1.13.2 等版本无 Registry.MATERIAL，回退至 Material.values()
        }
        if (items.isEmpty()) {
            for (Material material : Material.values()) {
                addMaterialItemId(items, material);
            }
        }
        return new ArrayList<>(items);
    }

    private void addMaterialItemId(Set<String> items, Material material) {
        if (material == null || material == Material.AIR || material.name().startsWith("LEGACY_") || !isItemMaterial(material)) {
            return;
        }
        String itemId;
        try {
            itemId = material.getKey().toString();
        } catch (Throwable ignored) {
            itemId = "minecraft:" + material.name().toLowerCase(Locale.ROOT);
        }
        if (!GBCUrlValidator.isBlank(itemId)) {
            items.add(itemId);
        }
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
        String normalizedId = itemId.trim().toLowerCase(Locale.ROOT);
        Material material = resolveMaterial(normalizedId);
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

    private Material resolveMaterial(String normalizedId) {
        // 优先尝试 Registry.MATERIAL.get(NamespacedKey)（1.14+ / 26.x 标准方式）
        try {
            NamespacedKey key = null;
            if (!normalizedId.contains(":")) {
                key = NamespacedKey.minecraft(normalizedId);
            } else if (normalizedId.startsWith("minecraft:")) {
                key = NamespacedKey.minecraft(normalizedId.substring("minecraft:".length()));
            } else {
                Method fromStringMethod = NamespacedKey.class.getMethod("fromString", String.class);
                key = (NamespacedKey) fromStringMethod.invoke(null, normalizedId);
            }
            if (key != null) {
                Class<?> registryClass = Class.forName("org.bukkit.Registry");
                Object materialRegistry = registryClass.getField("MATERIAL").get(null);
                Method getMethod = registryClass.getMethod("get", NamespacedKey.class);
                Object found = getMethod.invoke(materialRegistry, key);
                if (found instanceof Material) {
                    return (Material) found;
                }
            }
        } catch (Throwable ignored) {
            // 回退至 Material.matchMaterial
        }
        Material material = Material.matchMaterial(normalizedId);
        if (material == null && normalizedId.contains(":")) {
            material = Material.matchMaterial(normalizedId.substring(normalizedId.indexOf(':') + 1));
        }
        return material;
    }

    private boolean isItemMaterial(Material material) {
        try {
            return material.isItem();
        } catch (NoSuchMethodError ignored) {
            return material != Material.AIR;
        }
    }

    // ==================== Bukkit / Paper / Folia 调度兼容层 ====================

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

    @Override
    public void runAsync(Runnable task) {
        if (foliaServer) {
            try {
                Object scheduler = getAsyncSchedulerMethod.invoke(null);
                asyncRunNowMethod.invoke(scheduler, this, asTaskConsumer(task));
                return;
            } catch (Throwable ignored) {
                // fallback
            }
        }
        Bukkit.getScheduler().runTaskAsynchronously(this, task);
    }

    @Override
    public void runSync(Runnable task) {
        if (foliaServer) {
            try {
                Object scheduler = getGlobalRegionSchedulerMethod.invoke(null);
                globalExecuteMethod.invoke(scheduler, this, task);
                return;
            } catch (Throwable ignored) {
                // fallback
            }
        }
        Bukkit.getScheduler().runTask(this, task);
    }

    @Override
    public void runPlayerTask(UUID playerId, Runnable task) {
        Player player = Bukkit.getPlayer(playerId);
        if (foliaServer && player != null) {
            try {
                Object scheduler = getEntitySchedulerMethod.invoke(player);
                entityRunMethod.invoke(scheduler, this, asTaskConsumer(task), null);
                return;
            } catch (Throwable ignored) {
                // fallback
            }
        }
        Bukkit.getScheduler().runTask(this, task);
    }

    @Override
    public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
        long delayTicks = Math.max(1L, delaySeconds * 20L);
        long periodTicks = Math.max(1L, periodSeconds * 20L);
        final Object handle;
        if (foliaServer) {
            Object foliaHandle = null;
            try {
                Object scheduler = getGlobalRegionSchedulerMethod.invoke(null);
                foliaHandle = globalRunAtFixedRateMethod.invoke(scheduler, this, asTaskConsumer(task), delayTicks, periodTicks);
            } catch (Throwable ignored) {
                foliaHandle = Bukkit.getScheduler().runTaskTimer(this, task, delayTicks, periodTicks);
            }
            handle = foliaHandle;
        } else {
            handle = Bukkit.getScheduler().runTaskTimer(this, task, delayTicks, periodTicks);
        }
        return () -> {
            if (handle == null) {
                return;
            }
            try {
                handle.getClass().getMethod("cancel").invoke(handle);
            } catch (Throwable ignored) {
                // ignore
            }
        };
    }

    private static Consumer<Object> asTaskConsumer(final Runnable task) {
        return ignored -> task.run();
    }
}
