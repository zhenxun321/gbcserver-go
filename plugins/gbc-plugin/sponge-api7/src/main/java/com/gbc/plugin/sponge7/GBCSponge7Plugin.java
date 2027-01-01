package com.gbc.plugin.sponge7;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.core.GBCModels;
import com.gbc.plugin.core.GBCPlatform;
import com.gbc.plugin.core.GBCUrlValidator;
import com.gbc.plugin.core.SimpleYamlConfig;
import com.google.inject.Inject;
import org.slf4j.Logger;
import org.spongepowered.api.Sponge;
import org.spongepowered.api.command.CommandResult;
import org.spongepowered.api.command.CommandSource;
import org.spongepowered.api.command.args.CommandContext;
import org.spongepowered.api.command.args.GenericArguments;
import org.spongepowered.api.command.spec.CommandSpec;
import org.spongepowered.api.config.ConfigDir;
import org.spongepowered.api.data.key.Keys;
import org.spongepowered.api.entity.Entity;
import org.spongepowered.api.entity.EntityTypes;
import org.spongepowered.api.entity.living.player.Player;
import org.spongepowered.api.event.Listener;
import org.spongepowered.api.event.Order;
import org.spongepowered.api.event.command.SendCommandEvent;
import org.spongepowered.api.event.game.state.GameStartedServerEvent;
import org.spongepowered.api.event.game.state.GameStoppingServerEvent;
import org.spongepowered.api.event.network.ClientConnectionEvent;
import org.spongepowered.api.item.ItemType;
import org.spongepowered.api.item.ItemTypes;
import org.spongepowered.api.item.inventory.ItemStack;
import org.spongepowered.api.item.inventory.ItemStackSnapshot;
import org.spongepowered.api.item.inventory.transaction.InventoryTransactionResult;
import org.spongepowered.api.plugin.Plugin;
import org.spongepowered.api.scheduler.Task;
import org.spongepowered.api.text.Text;

import java.io.IOException;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Optional;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

/**
 * GBCPlugin SpongeAPI 7 独立发行版（SpongeForge / SpongeVanilla，MC 1.12.2）。
 */
@Plugin(
        id = "gbcplugin",
        name = "GBCPlugin",
        version = "1.1.2",
        description = "SpongeAPI 7 (MC 1.12.2) plugin for GBC whitelist sync and coupon redemption.",
        authors = {"GBC_Team"}
)
public final class GBCSponge7Plugin implements GBCPlatform {
    private static final String PLUGIN_VERSION = "1.1.2";

    @Inject
    private Logger logger;

    @Inject
    @ConfigDir(sharedRoot = false)
    private Path configDir;

    private GBCEngine engine;
    private volatile boolean enabled = false;

    @Listener
    public void onServerStarted(GameStartedServerEvent event) {
        try {
            SimpleYamlConfig.ensureDefaultConfig(configDir);
        } catch (IOException ex) {
            logger.error("无法创建默认配置文件 config.yml", ex);
            return;
        }

        engine = new GBCEngine(this);
        String error = engine.start();
        if (error != null) {
            logger.error(error);
            return;
        }
        enabled = true;
        registerCommands();
    }

    @Listener
    public void onServerStopping(GameStoppingServerEvent event) {
        enabled = false;
        if (engine != null) {
            engine.stop();
        }
    }

    private void registerCommands() {
        CommandSpec couponSpec = CommandSpec.builder()
                .description(Text.of("Redeem a coupon code."))
                .permission("coupon.use")
                .arguments(GenericArguments.optional(GenericArguments.string(Text.of("code"))))
                .executor((CommandSource src, CommandContext args) -> {
                    if (!enabled || engine == null) {
                        src.sendMessage(Text.of("GBCPlugin is not enabled."));
                        return CommandResult.empty();
                    }
                    if (!(src instanceof Player)) {
                        src.sendMessage(Text.of("Only players can use this command."));
                        return CommandResult.empty();
                    }
                    Player player = (Player) src;
                    Optional<String> code = args.getOne("code");
                    if (!code.isPresent() || GBCUrlValidator.isBlank(code.get())) {
                        player.sendMessage(Text.of("Usage: /coupon <code>"));
                        return CommandResult.empty();
                    }
                    engine.handleCouponCommand(player.getUniqueId(), player.getName(), code.get());
                    return CommandResult.success();
                })
                .build();

        CommandSpec gbcSpec = CommandSpec.builder()
                .description(Text.of("Manage GBCPlugin configuration."))
                .permission("gbc.admin")
                .arguments(GenericArguments.optional(GenericArguments.string(Text.of("action"))))
                .executor((CommandSource src, CommandContext args) -> {
                    Optional<String> action = args.getOne("action");
                    if (!action.isPresent() || !"reload".equalsIgnoreCase(action.get())) {
                        src.sendMessage(Text.of("Usage: /gbc reload"));
                        return CommandResult.empty();
                    }
                    if (engine == null) {
                        engine = new GBCEngine(this);
                    }
                    src.sendMessage(Text.of(engine.reload()));
                    return CommandResult.success();
                })
                .build();

        Sponge.getCommandManager().register(this, couponSpec, "coupon");
        Sponge.getCommandManager().register(this, gbcSpec, "gbc");
    }

    @Listener(order = Order.FIRST)
    public void onAuth(ClientConnectionEvent.Auth event) {
        if (!enabled || engine == null) {
            return;
        }
        UUID playerId = event.getProfile().getUniqueId();
        String playerName = event.getProfile().getName().orElse("");
        boolean isAsync = !Sponge.getServer().isMainThread();
        GBCModels.PreLoginDecision decision = engine.onPreLogin(playerId, playerName, isAsync);
        if (!decision.allowed) {
            event.setMessage(Text.of(decision.denyMessage));
            event.setCancelled(true);
        }
    }

    @Listener(order = Order.FIRST)
    public void onSendCommand(SendCommandEvent event) {
        if (!enabled || engine == null) {
            return;
        }
        String commandLine = event.getCommand();
        if (event.getArguments() != null && !event.getArguments().isEmpty()) {
            commandLine = commandLine + " " + event.getArguments();
        }
        if (engine.isManagedVanillaWhitelistCommand(commandLine)) {
            event.setCancelled(true);
            event.getCause().first(CommandSource.class)
                    .ifPresent(src -> src.sendMessage(Text.of(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE)));
        }
    }

    @Listener(order = Order.POST)
    public void onJoin(ClientConnectionEvent.Join event) {
        if (!enabled || engine == null) {
            return;
        }
        Player player = event.getTargetEntity();
        engine.onPlayerJoin(player.getUniqueId(), player.getName());
    }

    @Listener(order = Order.POST)
    public void onDisconnect(ClientConnectionEvent.Disconnect event) {
        if (!enabled || engine == null) {
            return;
        }
        Player player = event.getTargetEntity();
        engine.onPlayerQuit(player.getUniqueId(), player.getName());
    }

    // ==================== GBCPlatform 实现 ====================

    @Override
    public String getPluginVersion() {
        return PLUGIN_VERSION;
    }

    @Override
    public String getServerVersion() {
        return "SpongeAPI7-" + Sponge.getPlatform().getMinecraftVersion().getName();
    }

    @Override
    public Path getDataDir() {
        return configDir;
    }

    @Override
    public GBCModels.ConfigValues loadConfig() {
        try {
            SimpleYamlConfig.ensureDefaultConfig(configDir);
            return SimpleYamlConfig.loadFromFile(configDir.resolve("config.yml"));
        } catch (IOException ex) {
            logger.error("读取 config.yml 失败", ex);
            return null;
        }
    }

    @Override
    public void logInfo(String message) {
        logger.info(message);
    }

    @Override
    public void logWarning(String message) {
        logger.warn(message);
    }

    @Override
    public void logSevere(String message, Throwable error) {
        if (error != null) {
            logger.error(message, error);
        } else {
            logger.error(message);
        }
    }

    @Override
    public void runAsync(Runnable task) {
        Task.builder().async().execute(task).submit(this);
    }

    @Override
    public void runSync(Runnable task) {
        Task.builder().execute(task).submit(this);
    }

    @Override
    public void runPlayerTask(UUID playerId, Runnable task) {
        Task.builder().execute(task).submit(this);
    }

    @Override
    public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
        final Task handle = Task.builder()
                .delay(Math.max(1L, delaySeconds), TimeUnit.SECONDS)
                .interval(Math.max(1L, periodSeconds), TimeUnit.SECONDS)
                .execute(task)
                .submit(this);
        return handle::cancel;
    }

    @Override
    public boolean isPlayerOnline(UUID playerId) {
        Optional<Player> player = Sponge.getServer().getPlayer(playerId);
        return player.isPresent() && player.get().isOnline();
    }

    @Override
    public List<GBCModels.OnlinePlayer> getOnlinePlayers() {
        List<GBCModels.OnlinePlayer> list = new ArrayList<>();
        for (Player player : Sponge.getServer().getOnlinePlayers()) {
            list.add(new GBCModels.OnlinePlayer(player.getUniqueId(), player.getName()));
        }
        return list;
    }

    @Override
    public void sendPlayerMessage(UUID playerId, String message) {
        Sponge.getServer().getPlayer(playerId).ifPresent(player -> player.sendMessage(Text.of(message)));
    }

    @Override
    public void kickPlayer(UUID playerId, String reason) {
        Sponge.getServer().getPlayer(playerId).ifPresent(player -> player.kick(Text.of(reason)));
    }

    @Override
    public List<String> collectServerItemIds() {
        Set<String> items = new LinkedHashSet<>();
        for (ItemType type : Sponge.getRegistry().getAllOf(ItemType.class)) {
            if (type == null || type == ItemTypes.AIR || type == ItemTypes.NONE) {
                continue;
            }
            String id = type.getId();
            if (!GBCUrlValidator.isBlank(id)) {
                items.add(id.toLowerCase(Locale.ROOT));
            }
        }
        return new ArrayList<>(items);
    }

    @Override
    public boolean disableVanillaWhitelist() {
        if (!Sponge.getServer().hasWhitelist()) {
            return false;
        }
        Sponge.getServer().setHasWhitelist(false);
        return true;
    }

    @Override
    public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) {
        Optional<Player> optPlayer = Sponge.getServer().getPlayer(playerId);
        if (!optPlayer.isPresent() || !optPlayer.get().isOnline()) {
            return false;
        }
        Player player = optPlayer.get();
        List<ItemStack> prepared = new ArrayList<>();
        for (GBCModels.ItemReward reward : rewards) {
            List<ItemStack> stacks = createItemStacks(reward.itemId, reward.amount);
            if (stacks == null || stacks.isEmpty()) {
                player.sendMessage(Text.of("Coupon rewards contain an invalid item. The receipt is kept for retry after the item configuration is fixed."));
                return false;
            }
            prepared.addAll(stacks);
        }
        for (ItemStack stack : prepared) {
            InventoryTransactionResult result = player.getInventory().offer(stack);
            for (ItemStackSnapshot rejected : result.getRejectedItems()) {
                Entity itemEntity = player.getWorld().createEntity(EntityTypes.ITEM, player.getLocation().getPosition());
                itemEntity.offer(Keys.REPRESENTED_ITEM, rejected);
                player.getWorld().spawnEntity(itemEntity);
            }
        }
        return true;
    }

    private List<ItemStack> createItemStacks(String itemId, int amount) {
        if (GBCUrlValidator.isBlank(itemId) || amount < 1 || amount > engine.getMaxItemAmount()) {
            logger.warn("Invalid coupon reward: {} x{}", itemId, amount);
            return null;
        }
        String normalized = itemId.trim().toLowerCase(Locale.ROOT);
        Optional<ItemType> optType = Sponge.getRegistry().getType(ItemType.class, normalized);
        if (!optType.isPresent() && !normalized.contains(":")) {
            optType = Sponge.getRegistry().getType(ItemType.class, "minecraft:" + normalized);
        }
        if (!optType.isPresent() || optType.get() == ItemTypes.AIR || optType.get() == ItemTypes.NONE) {
            logger.warn("Unknown SpongeAPI 7 coupon item ID: {}", itemId);
            return null;
        }
        ItemType itemType = optType.get();
        int maxStack = Math.max(1, itemType.getMaxStackQuantity());
        List<ItemStack> stacks = new ArrayList<>();
        int remaining = amount;
        while (remaining > 0) {
            int qty = Math.min(remaining, maxStack);
            stacks.add(ItemStack.builder().itemType(itemType).quantity(qty).build());
            remaining -= qty;
        }
        return stacks;
    }
}
