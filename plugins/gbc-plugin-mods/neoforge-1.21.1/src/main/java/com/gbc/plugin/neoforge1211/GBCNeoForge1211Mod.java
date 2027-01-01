package com.gbc.plugin.neoforge1211;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.core.GBCModels;
import com.gbc.plugin.core.GBCPlatform;
import com.gbc.plugin.core.GBCUrlValidator;
import com.gbc.plugin.core.SimpleYamlConfig;
import com.mojang.authlib.GameProfile;
import com.mojang.brigadier.arguments.StringArgumentType;
import net.minecraft.commands.Commands;
import net.minecraft.core.registries.BuiltInRegistries;
import net.minecraft.network.chat.Component;
import net.minecraft.network.protocol.common.custom.CustomPacketPayload;
import net.minecraft.resources.ResourceKey;
import net.minecraft.resources.ResourceLocation;
import net.minecraft.server.MinecraftServer;
import net.minecraft.server.level.ServerPlayer;
import net.minecraft.server.network.ConfigurationTask;
import net.minecraft.server.network.ServerConfigurationPacketListenerImpl;
import net.minecraft.world.item.Item;
import net.minecraft.world.item.ItemStack;
import net.minecraft.world.item.Items;
import net.neoforged.bus.api.IEventBus;
import net.neoforged.bus.api.SubscribeEvent;
import net.neoforged.fml.common.Mod;
import net.neoforged.fml.loading.FMLPaths;
import net.neoforged.neoforge.common.NeoForge;
import net.neoforged.neoforge.event.CommandEvent;
import net.neoforged.neoforge.event.RegisterCommandsEvent;
import net.neoforged.neoforge.event.entity.player.PlayerEvent;
import net.neoforged.neoforge.event.server.ServerStartedEvent;
import net.neoforged.neoforge.event.server.ServerStoppingEvent;
import net.neoforged.neoforge.network.configuration.ICustomConfigurationTask;
import net.neoforged.neoforge.network.event.RegisterConfigurationTasksEvent;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

import java.io.IOException;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import java.util.function.Consumer;

/**
 * GBCPlugin NeoForge 1.21.1 独立发行版（Java 21，纯服务端模组）。
 */
@Mod("gbcplugin")
public final class GBCNeoForge1211Mod implements GBCPlatform {
    private static final String PLUGIN_VERSION = "1.1.2";
    private static final Logger LOGGER = LoggerFactory.getLogger("GBCPlugin");
    private static final ConfigurationTask.Type WHITELIST_TASK_TYPE =
            new ConfigurationTask.Type(ResourceLocation.fromNamespaceAndPath("gbcplugin", "whitelist_check"));

    private final Path configDir = FMLPaths.CONFIGDIR.get().resolve("gbcplugin");
    private final ExecutorService asyncExecutor = Executors.newCachedThreadPool(r -> {
        Thread t = new Thread(r, "GBCPlugin-Async");
        t.setDaemon(true);
        return t;
    });
    private final ScheduledExecutorService timerExecutor = Executors.newSingleThreadScheduledExecutor(r -> {
        Thread t = new Thread(r, "GBCPlugin-Timer");
        t.setDaemon(true);
        return t;
    });

    private volatile MinecraftServer server;
    private volatile GBCEngine engine;
    private volatile boolean enabled = false;

    public GBCNeoForge1211Mod(IEventBus modEventBus) {
        modEventBus.addListener(this::onRegisterConfigurationTasks);
        NeoForge.EVENT_BUS.register(this);
    }

    private void onRegisterConfigurationTasks(RegisterConfigurationTasksEvent event) {
        GBCEngine current = this.engine;
        if (!enabled || current == null) {
            return;
        }
        if (!(event.getListener() instanceof ServerConfigurationPacketListenerImpl listener)) {
            return;
        }
        event.register(new ICustomConfigurationTask() {
            @Override
            public void run(Consumer<CustomPacketPayload> sender) {
                GameProfile profile = listener.getOwner();
                if (profile == null || profile.getId() == null || GBCUrlValidator.isBlank(profile.getName())) {
                    listener.finishCurrentTask(WHITELIST_TASK_TYPE);
                    return;
                }
                asyncExecutor.submit(() -> {
                    GBCModels.PreLoginDecision decision = current.onPreLogin(profile.getId(), profile.getName(), true);
                    runSync(() -> {
                        if (!decision.allowed) {
                            listener.disconnect(Component.literal(decision.denyMessage));
                        } else {
                            listener.finishCurrentTask(WHITELIST_TASK_TYPE);
                        }
                    });
                });
            }

            @Override
            public ConfigurationTask.Type type() {
                return WHITELIST_TASK_TYPE;
            }
        });
    }

    @SubscribeEvent
    public void onServerStarted(ServerStartedEvent event) {
        this.server = event.getServer();
        try {
            SimpleYamlConfig.ensureDefaultConfig(configDir);
        } catch (IOException ex) {
            LOGGER.error("无法创建默认配置文件 config.yml", ex);
            return;
        }
        GBCEngine nextEngine = new GBCEngine(this);
        String error = nextEngine.start();
        if (error != null) {
            LOGGER.error(error);
            return;
        }
        this.engine = nextEngine;
        this.enabled = true;
    }

    @SubscribeEvent
    public void onServerStopping(ServerStoppingEvent event) {
        this.enabled = false;
        GBCEngine current = this.engine;
        if (current != null) {
            current.stop();
        }
        timerExecutor.shutdownNow();
        asyncExecutor.shutdownNow();
    }

    @SubscribeEvent
    public void onCommand(CommandEvent event) {
        GBCEngine current = this.engine;
        if (!enabled || current == null) {
            return;
        }
        String input = event.getParseResults().getReader().getString();
        if (current.isManagedVanillaWhitelistCommand(input)) {
            event.setCanceled(true);
            event.getParseResults().getContext().getSource().sendFailure(
                    Component.literal(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE));
        }
    }

    @SubscribeEvent
    public void onRegisterCommands(RegisterCommandsEvent event) {
        event.getDispatcher().register(Commands.literal("coupon")
                .then(Commands.argument("code", StringArgumentType.word())
                        .executes(ctx -> {
                            GBCEngine current = this.engine;
                            if (!enabled || current == null) {
                                ctx.getSource().sendFailure(Component.literal("GBCPlugin is not enabled."));
                                return 0;
                            }
                            ServerPlayer player = ctx.getSource().getPlayer();
                            if (player == null) {
                                ctx.getSource().sendFailure(Component.literal("Only players can use this command."));
                                return 0;
                            }
                            String code = StringArgumentType.getString(ctx, "code").trim();
                            if (GBCUrlValidator.isBlank(code)) {
                                ctx.getSource().sendFailure(Component.literal("Usage: /coupon <code>"));
                                return 0;
                            }
                            current.handleCouponCommand(player.getUUID(), player.getGameProfile().getName(), code);
                            return 1;
                        })));

        event.getDispatcher().register(Commands.literal("gbc")
                .requires(source -> source.hasPermission(2))
                .then(Commands.literal("reload")
                        .executes(ctx -> {
                            if (this.engine == null) {
                                this.engine = new GBCEngine(this);
                            }
                            String result = this.engine.reload();
                            ctx.getSource().sendSuccess(() -> Component.literal(result), false);
                            return 1;
                        })));
    }

    @SubscribeEvent
    public void onPlayerLoggedIn(PlayerEvent.PlayerLoggedInEvent event) {
        GBCEngine current = this.engine;
        if (!enabled || current == null || !(event.getEntity() instanceof ServerPlayer player)) {
            return;
        }
        current.onPlayerJoin(player.getUUID(), player.getGameProfile().getName());
    }

    @SubscribeEvent
    public void onPlayerLoggedOut(PlayerEvent.PlayerLoggedOutEvent event) {
        GBCEngine current = this.engine;
        if (!enabled || current == null || !(event.getEntity() instanceof ServerPlayer player)) {
            return;
        }
        current.onPlayerQuit(player.getUUID(), player.getGameProfile().getName());
    }

    // ==================== GBCPlatform 实现 ====================

    @Override
    public String getPluginVersion() {
        return PLUGIN_VERSION;
    }

    @Override
    public String getServerVersion() {
        MinecraftServer current = this.server;
        String mc = current != null ? current.getServerVersion() : "1.21.1";
        return "NeoForge-" + mc;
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
            LOGGER.error("读取 config.yml 失败", ex);
            return null;
        }
    }

    @Override
    public void logInfo(String message) {
        LOGGER.info(message);
    }

    @Override
    public void logWarning(String message) {
        LOGGER.warn(message);
    }

    @Override
    public void logSevere(String message, Throwable error) {
        if (error != null) {
            LOGGER.error(message, error);
        } else {
            LOGGER.error(message);
        }
    }

    @Override
    public void runAsync(Runnable task) {
        if (!asyncExecutor.isShutdown()) {
            asyncExecutor.submit(task);
        }
    }

    @Override
    public void runSync(Runnable task) {
        MinecraftServer current = this.server;
        if (current != null) {
            current.execute(task);
        }
    }

    @Override
    public void runPlayerTask(UUID playerId, Runnable task) {
        runSync(task);
    }

    @Override
    public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
        if (timerExecutor.isShutdown()) {
            return () -> {};
        }
        ScheduledFuture<?> future = timerExecutor.scheduleAtFixedRate(
                () -> runSync(task),
                Math.max(1L, delaySeconds),
                Math.max(1L, periodSeconds),
                TimeUnit.SECONDS
        );
        return () -> future.cancel(false);
    }

    @Override
    public boolean isPlayerOnline(UUID playerId) {
        MinecraftServer current = this.server;
        return current != null && current.getPlayerList().getPlayer(playerId) != null;
    }

    @Override
    public List<GBCModels.OnlinePlayer> getOnlinePlayers() {
        MinecraftServer current = this.server;
        if (current == null) {
            return Collections.emptyList();
        }
        List<GBCModels.OnlinePlayer> list = new ArrayList<>();
        for (ServerPlayer player : current.getPlayerList().getPlayers()) {
            list.add(new GBCModels.OnlinePlayer(player.getUUID(), player.getGameProfile().getName()));
        }
        return list;
    }

    @Override
    public void sendPlayerMessage(UUID playerId, String message) {
        MinecraftServer current = this.server;
        if (current == null) {
            return;
        }
        ServerPlayer player = current.getPlayerList().getPlayer(playerId);
        if (player != null) {
            player.sendSystemMessage(Component.literal(message));
        }
    }

    @Override
    public void kickPlayer(UUID playerId, String reason) {
        MinecraftServer current = this.server;
        if (current == null) {
            return;
        }
        ServerPlayer player = current.getPlayerList().getPlayer(playerId);
        if (player != null) {
            player.connection.disconnect(Component.literal(reason));
        }
    }

    @Override
    public List<String> collectServerItemIds() {
        Set<String> items = new LinkedHashSet<>();
        for (Map.Entry<ResourceKey<Item>, Item> entry : BuiltInRegistries.ITEM.entrySet()) {
            if (entry.getValue() != null && entry.getValue() != Items.AIR) {
                items.add(entry.getKey().location().toString().toLowerCase(Locale.ROOT));
            }
        }
        return new ArrayList<>(items);
    }

    @Override
    public boolean disableVanillaWhitelist() {
        MinecraftServer currentServer = this.server;
        if (currentServer == null) {
            return false;
        }
        boolean wasUsing = currentServer.getPlayerList().isUsingWhitelist();
        boolean wasEnforced = currentServer.isEnforceWhitelist();
        if (!wasUsing && !wasEnforced) {
            return false;
        }
        currentServer.getPlayerList().setUsingWhiteList(false);
        currentServer.setEnforceWhitelist(false);
        return true;
    }

    @Override
    public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) {
        MinecraftServer current = this.server;
        if (current == null) {
            return false;
        }
        ServerPlayer player = current.getPlayerList().getPlayer(playerId);
        if (player == null) {
            return false;
        }
        List<ItemStack> prepared = new ArrayList<>();
        for (GBCModels.ItemReward reward : rewards) {
            List<ItemStack> stacks = createItemStacks(reward.itemId, reward.amount);
            if (stacks == null || stacks.isEmpty()) {
                player.sendSystemMessage(Component.literal("Coupon rewards contain an invalid item. The receipt is kept for retry after the item configuration is fixed."));
                return false;
            }
            prepared.addAll(stacks);
        }
        for (ItemStack stack : prepared) {
            if (!player.getInventory().add(stack) && !stack.isEmpty()) {
                player.drop(stack, false);
            }
        }
        player.inventoryMenu.broadcastChanges();
        return true;
    }

    private List<ItemStack> createItemStacks(String rawItemId, int totalAmount) {
        if (GBCUrlValidator.isBlank(rawItemId) || totalAmount <= 0) {
            return null;
        }
        String normalized = rawItemId.trim().toLowerCase(Locale.ROOT);
        if (!normalized.contains(":")) {
            normalized = "minecraft:" + normalized;
        }
        ResourceLocation loc = ResourceLocation.tryParse(normalized);
        if (loc == null) {
            return null;
        }
        Optional<Item> optItem = BuiltInRegistries.ITEM.getOptional(loc);
        if (!optItem.isPresent() || optItem.get() == Items.AIR) {
            return null;
        }
        Item item = optItem.get();
        int maxStack = Math.max(1, item.getDefaultMaxStackSize());
        int remaining = totalAmount;
        List<ItemStack> result = new ArrayList<>();
        while (remaining > 0) {
            int count = Math.min(remaining, maxStack);
            result.add(new ItemStack(item, count));
            remaining -= count;
        }
        return result;
    }
}
