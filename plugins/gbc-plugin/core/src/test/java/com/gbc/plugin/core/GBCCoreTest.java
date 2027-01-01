package com.gbc.plugin.core;

import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Collections;
import java.util.List;
import java.util.UUID;

import static org.junit.Assert.*;

public class GBCCoreTest {
    @Rule
    public TemporaryFolder tempFolder = new TemporaryFolder();

    @Test
    public void testUrlValidatorRules() {
        assertEquals(URI.create("http://127.0.0.1:18094"), GBCUrlValidator.validateApiUrl("http://127.0.0.1:18094/"));
        assertEquals(URI.create("http://localhost:18094"), GBCUrlValidator.validateApiUrl("http://localhost:18094"));
        assertEquals(URI.create("http://10.20.0.5:18094"), GBCUrlValidator.validateApiUrl("http://10.20.0.5:18094"));
        assertEquals(URI.create("http://192.168.1.10:18094"), GBCUrlValidator.validateApiUrl("http://192.168.1.10:18094"));
        assertEquals(URI.create("https://console.example.com/plugin-api"),
                GBCUrlValidator.validateApiUrl("https://console.example.com/plugin-api/"));

        try {
            GBCUrlValidator.validateApiUrl("http://console.example.com/plugin-api");
            fail("Expected public domain HTTP to be rejected");
        } catch (IllegalArgumentException expected) {
            assertTrue(expected.getMessage().contains("HTTPS"));
        }

        try {
            GBCUrlValidator.validateApiUrl("http://8.8.8.8:18094");
            fail("Expected public IP HTTP to be rejected");
        } catch (IllegalArgumentException expected) {
            assertTrue(expected.getMessage().contains("HTTPS"));
        }

        try {
            GBCUrlValidator.validateApiUrl("https://console.example.com/../etc");
            fail("Expected path traversal to be rejected");
        } catch (IllegalArgumentException expected) {
            assertTrue(expected.getMessage().contains(".."));
        }
    }

    @Test
    public void testSimpleYamlConfig() throws Exception {
        Path dir = tempFolder.newFolder("cfg").toPath();
        SimpleYamlConfig.ensureDefaultConfig(dir);
        Path file = dir.resolve("config.yml");
        assertTrue(Files.isRegularFile(file));

        GBCModels.ConfigValues defaults = SimpleYamlConfig.loadFromFile(file);
        assertEquals("http://127.0.0.1:18094", defaults.apiUrl);
        assertEquals("CHANGE_ME", defaults.pluginToken);
        assertTrue(defaults.whitelistEnabled);
        assertTrue(defaults.couponEnabled);
        assertEquals(30L, defaults.heartbeatIntervalSeconds);
        assertEquals(2304, defaults.maxItemAmount);

        String custom = "api-url: 'https://gbc.example.com/plugin-api' # comment\n"
                + "plugin-token: \"tok_12345\"\n"
                + "request-timeout-seconds: 5\n"
                + "modules:\n"
                + "  whitelist:\n"
                + "    enabled: false\n"
                + "    heartbeat-interval-seconds: 45\n"
                + "  coupon:\n"
                + "    enabled: true\n"
                + "    max-item-amount: 512\n";
        Files.write(file, custom.getBytes(StandardCharsets.UTF_8));
        GBCModels.ConfigValues parsed = SimpleYamlConfig.loadFromFile(file);
        assertEquals("https://gbc.example.com/plugin-api", parsed.apiUrl);
        assertEquals("tok_12345", parsed.pluginToken);
        assertEquals(5L, parsed.requestTimeoutSeconds);
        assertFalse(parsed.whitelistEnabled);
        assertEquals(45L, parsed.heartbeatIntervalSeconds);
        assertTrue(parsed.couponEnabled);
        assertEquals(512, parsed.maxItemAmount);
    }

    @Test
    public void testDeliveryLedgerLifecycle() throws Exception {
        Path dir = tempFolder.newFolder("ledger").toPath();
        GBCDeliveryLedger ledger = new GBCDeliveryLedger(dir);
        UUID pid = UUID.randomUUID();

        GBCDeliveryLedger.PendingRequest r1 = ledger.getOrCreatePendingRequest(pid, "Steve", "WELCOME2026");
        GBCDeliveryLedger.PendingRequest r2 = ledger.getOrCreatePendingRequest(pid, "Steve", "welcome2026");
        assertFalse(GBCUrlValidator.isBlank(r1.requestId));
        assertEquals(r1.requestId, r2.requestId);

        assertTrue(ledger.savePendingDelivery(
                pid, "Steve", r1.requestId, r1.redemptionKey,
                Collections.singletonList(new GBCModels.ItemReward("minecraft:diamond", 16))));
        assertTrue(ledger.hasPendingDeliveries(pid));

        // Reload from disk to verify atomic persistence
        GBCDeliveryLedger reloaded = new GBCDeliveryLedger(dir);
        List<GBCDeliveryLedger.PendingReceipt> receipts = reloaded.listPendingDeliveries(pid);
        assertEquals(1, receipts.size());
        assertEquals("minecraft:diamond", receipts.get(0).rewards.get(0).itemId);
        assertEquals(16, receipts.get(0).rewards.get(0).amount);

        assertTrue(reloaded.finalizeDeliveredReceipt(pid, r1.requestId, r1.redemptionKey));
        assertFalse(reloaded.hasPendingDeliveries(pid));
    }

    @Test
    public void testWhitelistTakeoverLifecycleAndCommandFilter() throws Exception {
        Path dir = tempFolder.newFolder("takeover").toPath();
        final java.util.concurrent.atomic.AtomicInteger disableCalls = new java.util.concurrent.atomic.AtomicInteger(0);
        final java.util.concurrent.atomic.AtomicBoolean vanillaWhitelistOn = new java.util.concurrent.atomic.AtomicBoolean(true);
        final java.util.concurrent.atomic.AtomicReference<GBCModels.ConfigValues> currentConfig =
                new java.util.concurrent.atomic.AtomicReference<>(new GBCModels.ConfigValues(
                        true, false, "http://127.0.0.1:18094", "CHANGE_ME", 3L, 2304, 30L));
        final java.util.List<Runnable> scheduledTimers = new java.util.ArrayList<>();

        GBCPlatform stub = new GBCPlatform() {
            @Override public String getPluginVersion() { return "1.1.2"; }
            @Override public String getServerVersion() { return "Test 1.21.1"; }
            @Override public Path getDataDir() { return dir; }
            @Override public GBCModels.ConfigValues loadConfig() { return currentConfig.get(); }
            @Override public void logInfo(String message) {}
            @Override public void logWarning(String message) {}
            @Override public void logSevere(String message, Throwable error) {}
            @Override public void runAsync(Runnable task) {}
            @Override public void runSync(Runnable task) { task.run(); }
            @Override public void runPlayerTask(UUID playerId, Runnable task) { task.run(); }
            @Override public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
                scheduledTimers.add(task);
                return () -> {};
            }
            @Override public boolean isPlayerOnline(UUID playerId) { return false; }
            @Override public List<GBCModels.OnlinePlayer> getOnlinePlayers() { return Collections.emptyList(); }
            @Override public void sendPlayerMessage(UUID playerId, String message) {}
            @Override public void kickPlayer(UUID playerId, String reason) {}
            @Override public List<String> collectServerItemIds() { return Collections.emptyList(); }
            @Override public boolean disableVanillaWhitelist() {
                disableCalls.incrementAndGet();
                return vanillaWhitelistOn.getAndSet(false);
            }
            @Override public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) { return true; }
        };

        GBCEngine engine = new GBCEngine(stub);

        // 1. 占位令牌启动失败时，绝不能关闭原版白名单（避免裸奔）
        assertNotNull(engine.start());
        assertEquals(0, disableCalls.get());
        assertTrue(vanillaWhitelistOn.get());

        // 2. 配置有效令牌且启用白名单模块后，启动即强制关闭原版白名单
        currentConfig.set(new GBCModels.ConfigValues(
                true, true, "http://127.0.0.1:18094", "tok_valid_123", 3L, 2304, 30L));
        assertNull(engine.start());
        assertEquals(1, disableCalls.get());
        assertFalse(vanillaWhitelistOn.get());

        // 命令拦截判断
        assertTrue(engine.isManagedVanillaWhitelistCommand("/whitelist on"));
        assertTrue(engine.isManagedVanillaWhitelistCommand("whitelist add Steve"));
        assertTrue(engine.isManagedVanillaWhitelistCommand("/MINECRAFT:WHITELIST reload"));
        assertTrue(engine.isManagedVanillaWhitelistCommand("  /whitelist "));
        assertFalse(engine.isManagedVanillaWhitelistCommand("/whitelist2 on"));
        assertFalse(engine.isManagedVanillaWhitelistCommand("/coupon ABC123"));

        // 3. 心跳巡检发现原版白名单被外部重新开启时，自动再次关闭
        vanillaWhitelistOn.set(true);
        assertFalse(scheduledTimers.isEmpty());
        scheduledTimers.get(scheduledTimers.size() - 1).run();
        assertEquals(2, disableCalls.get());
        assertFalse(vanillaWhitelistOn.get());

        // 4. 关闭白名单模块重载后，不再接管原版白名单，也不再拦截 /whitelist 命令
        vanillaWhitelistOn.set(true);
        currentConfig.set(new GBCModels.ConfigValues(
                false, true, "http://127.0.0.1:18094", "tok_valid_123", 3L, 2304, 30L));
        engine.reload();
        assertEquals(2, disableCalls.get());
        assertTrue(vanillaWhitelistOn.get());
        assertFalse(engine.isManagedVanillaWhitelistCommand("/whitelist on"));
        assertFalse(engine.isManagedVanillaWhitelistCommand("minecraft:whitelist list"));
    }

    @Test
    public void testItemCatalogSyncRetriesOnHandshakeAndHeartbeatRecovery() throws Exception {
        Path dir = tempFolder.newFolder("catalog-retry").toPath();
        final java.util.concurrent.atomic.AtomicInteger syncAttempts = new java.util.concurrent.atomic.AtomicInteger(0);
        final java.util.concurrent.atomic.AtomicBoolean allowSyncSuccess = new java.util.concurrent.atomic.AtomicBoolean(false);
        final java.util.List<Runnable> scheduledTimers = new java.util.ArrayList<>();

        com.sun.net.httpserver.HttpServer server = com.sun.net.httpserver.HttpServer.create(
                new java.net.InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/handshake", exchange -> {
            byte[] body = "{\"success\":true}".getBytes(java.nio.charset.StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(200, body.length);
            try (java.io.OutputStream os = exchange.getResponseBody()) {
                os.write(body);
            }
        });
        server.createContext("/heartbeat", exchange -> {
            byte[] body = "{\"success\":true}".getBytes(java.nio.charset.StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(200, body.length);
            try (java.io.OutputStream os = exchange.getResponseBody()) {
                os.write(body);
            }
        });
        server.createContext("/items/sync", exchange -> {
            syncAttempts.incrementAndGet();
            int status = allowSyncSuccess.get() ? 200 : 503;
            byte[] body = (status == 200 ? "{\"success\":true}" : "{\"success\":false}")
                    .getBytes(java.nio.charset.StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json");
            exchange.sendResponseHeaders(status, body.length);
            try (java.io.OutputStream os = exchange.getResponseBody()) {
                os.write(body);
            }
        });
        server.start();
        try {
            String baseUrl = "http://127.0.0.1:" + server.getAddress().getPort();
            GBCModels.ConfigValues cfg = new GBCModels.ConfigValues(
                    false, true, baseUrl, "tok_retry_123", 3L, 2304, 30L);
            GBCPlatform stub = new GBCPlatform() {
                @Override public String getPluginVersion() { return "1.1.2"; }
                @Override public String getServerVersion() { return "Test 1.21.1"; }
                @Override public Path getDataDir() { return dir; }
                @Override public GBCModels.ConfigValues loadConfig() { return cfg; }
                @Override public void logInfo(String message) {}
                @Override public void logWarning(String message) {}
                @Override public void logSevere(String message, Throwable error) {}
                @Override public void runAsync(Runnable task) { task.run(); }
                @Override public void runSync(Runnable task) { task.run(); }
                @Override public void runPlayerTask(UUID playerId, Runnable task) { task.run(); }
                @Override public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
                    scheduledTimers.add(task);
                    return () -> {};
                }
                @Override public boolean isPlayerOnline(UUID playerId) { return false; }
                @Override public List<GBCModels.OnlinePlayer> getOnlinePlayers() { return Collections.emptyList(); }
                @Override public void sendPlayerMessage(UUID playerId, String message) {}
                @Override public void kickPlayer(UUID playerId, String reason) {}
                @Override public List<String> collectServerItemIds() {
                    return java.util.Arrays.asList("minecraft:stone", "custom:ruby");
                }
                @Override public boolean disableVanillaWhitelist() { return false; }
                @Override public boolean deliverItemRewards(UUID playerId, List<GBCModels.ItemReward> rewards) { return true; }
            };

            GBCEngine engine = new GBCEngine(stub);
            assertNull(engine.start());
            int afterStart = syncAttempts.get();
            assertTrue("initial sync should be attempted", afterStart >= 1);

            // Allow sync to succeed, then trigger heartbeat timer: should retry once and then stop retrying.
            allowSyncSuccess.set(true);
            assertFalse(scheduledTimers.isEmpty());
            scheduledTimers.get(scheduledTimers.size() - 1).run();
            int afterRecovery = syncAttempts.get();
            assertEquals("heartbeat recovery should retry failed item sync", afterStart + 1, afterRecovery);

            // Subsequent heartbeat should not re-sync once succeeded.
            scheduledTimers.get(scheduledTimers.size() - 1).run();
            assertEquals("already-synced catalog should not re-sync on subsequent heartbeats", afterRecovery, syncAttempts.get());
        } finally {
            server.stop(0);
        }
    }
}
