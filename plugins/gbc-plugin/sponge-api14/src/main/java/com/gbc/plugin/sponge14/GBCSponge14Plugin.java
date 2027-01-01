package com.gbc.plugin.sponge14;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.core.GBCModels;
import com.gbc.plugin.core.GBCPlatform;
import com.gbc.plugin.core.GBCUrlValidator;
import com.gbc.plugin.core.SimpleYamlConfig;
import com.google.inject.Inject;
import net.kyori.adventure.audience.Audience;
import net.kyori.adventure.text.Component;
import org.apache.logging.log4j.Logger;
import org.spongepowered.api.ResourceKey;
import org.spongepowered.api.Server;
import org.spongepowered.api.Sponge;
import org.spongepowered.api.command.Command;
import org.spongepowered.api.command.CommandCause;
import org.spongepowered.api.command.CommandCompletion;
import org.spongepowered.api.command.CommandResult;
import org.spongepowered.api.command.parameter.ArgumentReader;
import org.spongepowered.api.config.ConfigDir;
import org.spongepowered.api.data.Keys;
import org.spongepowered.api.entity.EntityTypes;
import org.spongepowered.api.entity.Item;
import org.spongepowered.api.entity.living.player.server.ServerPlayer;
import org.spongepowered.api.event.Listener;
import org.spongepowered.api.event.Order;
import org.spongepowered.api.event.command.ExecuteCommandEvent;
import org.spongepowered.api.event.lifecycle.RegisterCommandEvent;
import org.spongepowered.api.event.lifecycle.StartedEngineEvent;
import org.spongepowered.api.event.lifecycle.StoppingEngineEvent;
import org.spongepowered.api.event.network.ServerSideConnectionEvent;
import org.spongepowered.api.item.ItemType;
import org.spongepowered.api.item.ItemTypes;
import org.spongepowered.api.item.inventory.ItemStack;
import org.spongepowered.api.item.inventory.ItemStackSnapshot;
import org.spongepowered.api.item.inventory.transaction.InventoryTransactionResult;
import org.spongepowered.api.registry.RegistryEntry;
import org.spongepowered.api.registry.RegistryTypes;
import org.spongepowered.api.scheduler.ScheduledTask;
import org.spongepowered.api.scheduler.Task;
import org.spongepowered.plugin.PluginContainer;
import org.spongepowered.plugin.builtin.jvm.Plugin;

import java.io.IOException;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Optional;
import java.util.Set;
import java.util.UUID;

/**
 * GBCPlugin SpongeAPI 14 独立发行版（SpongeForge / SpongeNeo / SpongeVanilla，MC 1.21.4，Java 21）。
 */
@Plugin("gbcplugin")
public final class GBCSponge14Plugin implements GBCPlatform {
    private static final String PLUGIN_VERSION = "1.1.2";

    private final PluginContainer pluginContainer;
    private final Logger logger;
    private final Path configDir;

    private GBCEngine engine;
    private volatile boolean enabled = false;

    @Inject
    public GBCSponge14Plugin(PluginContainer pluginContainer,
                             Logger logger,
                             @ConfigDir(sharedRoot = false) Path configDir) {
        this.pluginContainer = pluginContainer;
        this.logger = logger;
        this.configDir = configDir;
    }

    @Listener
    public void onServerStarted(StartedEngineEvent<Server> event) {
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
    }

    @Listener
    public void onServerStopping(StoppingEngineEvent<Server> event) {
        enabled = false;
        if (engine != null) {
            engine.stop();
        }
    }

    @Listener
    public void onRegisterCommands(RegisterCommandEvent<Command.Raw> event) {
        event.register(pluginContainer, new CouponRawCommand(), "coupon");
        event.register(pluginContainer, new GbcAdminRawCommand(), "gbc");
    }

    @Listener(order = Order.FIRST)
    public void onAuth(ServerSideConnectionEvent.Auth event) {
        if (!enabled || engine == null) {
            return;
        }
        UUID playerId = event.profile().uniqueId();
        String playerName = event.profile().name().orElse("");
        boolean isAsync = !Sponge.server().onMainThread();
        GBCModels.PreLoginDecision decision = engine.onPreLogin(playerId, playerName, isAsync);
        if (!decision.allowed) {
            event.setMessage(Component.text(decision.denyMessage));
            event.setCancelled(true);
        }
    }

    @Listener(order = Order.FIRST)
    public void onExecuteCommand(ExecuteCommandEvent.Pre event) {
        if (!enabled || engine == null) {
            return;
        }
        if (engine.isManagedVanillaWhitelistCommand(event.command())) {
            event.setCancelled(true);
            event.commandCause().audience().sendMessage(Component.text(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE));
        }
    }

    @Listener(order = Order.POST)
    public void onJoin(ServerSideConnectionEvent.Join event) {
        if (!enabled || engine == null) {
            return;
        }
        ServerPlayer player = event.player();
        engine.onPlayerJoin(player.uniqueId(), player.name());
    }

    @Listener(order = Order.POST)
    public void onLeave(ServerSideConnectionEvent.Leave event) {
        if (!enabled || engine == null) {
            return;
        }
        ServerPlayer player = event.player();
        engine.onPlayerQuit(player.uniqueId(), player.name());
    }

    private final class CouponRawCommand implements Command.Raw {
        @Override
        public CommandResult process(CommandCause cause, ArgumentReader.Mutable arguments) {
            Audience audience = cause.audience();
            if (!enabled || engine == null) {
                audience.sendMessage(Component.text("GBCPlugin is not enabled."));
                return CommandResult.success();
            }
            if (!(cause.root() instanceof ServerPlayer)) {
                audience.sendMessage(Component.text("Only players can use this command."));
                return CommandResult.success();
            }
            String raw = arguments.remaining().trim();
            if (GBCUrlValidator.isBlank(raw) || raw.contains(" ")) {
                audience.sendMessage(Component.text("Usage: /coupon <code>"));
                return CommandResult.success();
            }
            ServerPlayer player = (ServerPlayer) cause.root();
            engine.handleCouponCommand(player.uniqueId(), player.name(), raw);
            return CommandResult.success();
        }

        @Override
        public List<CommandCompletion> complete(CommandCause cause, ArgumentReader.Mutable arguments) {
            return Collections.emptyList();
        }

        @Override
        public boolean canExecute(CommandCause cause) {
            return cause.hasPermission("coupon.use");
        }

        @Override
        public Optional<Component> shortDescription(CommandCause cause) {
            return Optional.of(Component.text("Redeem a coupon code."));
        }

        @Override
        public Optional<Component> extendedDescription(CommandCause cause) {
            return shortDescription(cause);
        }

        @Override
        public Component usage(CommandCause cause) {
            return Component.text("/coupon <code>");
        }
    }

    private final class GbcAdminRawCommand implements Command.Raw {
        @Override
        public CommandResult process(CommandCause cause, ArgumentReader.Mutable arguments) {
            Audience audience = cause.audience();
            String raw = arguments.remaining().trim();
            if (!"reload".equalsIgnoreCase(raw)) {
                audience.sendMessage(Component.text("Usage: /gbc reload"));
                return CommandResult.success();
            }
            if (engine == null) {
                engine = new GBCEngine(GBCSponge14Plugin.this);
            }
            audience.sendMessage(Component.text(engine.reload()));
            return CommandResult.success();
        }

        @Override
        public List<CommandCompletion> complete(CommandCause cause, ArgumentReader.Mutable arguments) {
            return Collections.singletonList(CommandCompletion.of("reload"));
        }

        @Override
        public boolean canExecute(CommandCause cause) {
            return cause.hasPermission("gbc.admin");
        }

        @Override
        public Optional<Component> shortDescription(CommandCause cause) {
            return Optional.of(Component.text("Manage GBCPlugin configuration."));
        }

        @Override
        public Optional<Component> extendedDescription(CommandCause cause) {
            return shortDescription(cause);
        }

        @Override
        public Component usage(CommandCause cause) {
            return Component.text("/gbc reload");
        }
    }

    // ==================== GBCPlatform 实现 ====================

    @Override
    public String getPluginVersion() {
        return PLUGIN_VERSION;
    }

    @Override
    public String getServerVersion() {
        return "SpongeAPI14-" + Sponge.platform().minecraftVersion().name();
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
        Sponge.asyncScheduler().submit(Task.builder().plugin(pluginContainer).execute(task).build());
    }

    @Override
    public void runSync(Runnable task) {
        Sponge.server().scheduler().submit(Task.builder().plugin(pluginContainer).execute(task).build());
    }

    @Override
    public void runPlayerTask(UUID playerId, Runnable task) {
        Sponge.server().scheduler().submit(Task.builder().plugin(pluginContainer).execute(task).build());
    }

    @Override
    public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
        final ScheduledTask handle = Sponge.server().scheduler().submit(Task.builder()
                .plugin(pluginContainer)
                .delay(Duration.ofSeconds(Math.max(1L, delaySeconds)))
                .interval(Duration.ofSeconds(Math.max(1L, periodSeconds)))
                .execute(task)
                .build());
        return handle::cancel;
    }

    @Override
    public boolean isPlayerOnline(UUID playerId) {
        Optional<ServerPlayer> player = Sponge.server().player(playerId);
        return player.isPresent() && player.get().isOnline();
    }

    @Override
    public List<GBCModels.OnlinePlayer> getOnlinePlayers() {
        List<GBCModels.OnlinePlayer> list = new ArrayList<>();
        for (ServerPlayer player : Sponge.server().onlinePlayers()) {
            list.add(new GBCModels.OnlinePlayer(player.uniqueId(), player.name()));
        }
        return list;
    }

    @Override
    public void sendPlayerMessage(UUID playerId, String message) {
        Sponge.server().player(playerId).ifPresent(player -> player.sendMessage(Component.text(message)));
    }

    @Override
    public void kickPlayer(UUID playerId, String reason) {
        Sponge.server().player(playerId).ifPresent(player -> player.kick(Component.text(reason)));
    }

    @Override
    public List<String> collectServerItemIds() {
        Set<String> items = new LinkedHashSet<>();
        ItemType air = ItemTypes.AIR.get();
        Sponge.game().registry(RegistryTypes.ITEM_TYPE).streamEntries().forEach((RegistryEntry<ItemType> entry) -> {
            if (entry.value() != null && entry.value() != air) {
                items.add(entry.key().asString().toLowerCase(Locale.ROOT));
            }
        });
        return new ArrayList<>(items);
    }

    @Override
    public boolean disableVanillaWhitelist() {
        if (!Sponge.server().isWhitelistEnabled()) {
            return false;
        }
        Sponge.server().setHasWhitelist(false);
        return true;
    }

    @Override
    public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) {
        Optional<ServerPlayer> optPlayer = Sponge.server().player(playerId);
        if (!optPlayer.isPresent() || !optPlayer.get().isOnline()) {
            return false;
        }
        ServerPlayer player = optPlayer.get();
        List<ItemStack> prepared = new ArrayList<>();
        for (GBCModels.ItemReward reward : rewards) {
            List<ItemStack> stacks = createItemStacks(reward.itemId, reward.amount);
            if (stacks == null || stacks.isEmpty()) {
                player.sendMessage(Component.text("Coupon rewards contain an invalid item. The receipt is kept for retry after the item configuration is fixed."));
                return false;
            }
            prepared.addAll(stacks);
        }
        for (ItemStack stack : prepared) {
            InventoryTransactionResult result = player.inventory().offer(stack);
            for (ItemStackSnapshot rejected : result.rejectedItems()) {
                Item itemEntity = player.world().createEntity(EntityTypes.ITEM.get(), player.position());
                itemEntity.offer(Keys.ITEM_STACK_SNAPSHOT, rejected);
                player.world().spawnEntity(itemEntity);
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
        if (!normalized.contains(":")) {
            normalized = "minecraft:" + normalized;
        }
        ResourceKey key;
        try {
            key = ResourceKey.resolve(normalized);
        } catch (IllegalArgumentException ex) {
            logger.warn("Invalid SpongeAPI 14 item key: {}", itemId);
            return null;
        }
        Optional<ItemType> optType = Sponge.game().registry(RegistryTypes.ITEM_TYPE).findValue(key);
        if (!optType.isPresent() || optType.get() == ItemTypes.AIR.get()) {
            logger.warn("Unknown SpongeAPI 14 coupon item ID: {}", itemId);
            return null;
        }
        ItemType itemType = optType.get();
        int maxStack = Math.max(1, itemType.maxStackQuantity());
        List<ItemStack> stacks = new ArrayList<>();
        int remaining = amount;
        while (remaining > 0) {
            int qty = Math.min(remaining, maxStack);
            stacks.add(ItemStack.of(itemType, qty));
            remaining -= qty;
        }
        return stacks;
    }
}
