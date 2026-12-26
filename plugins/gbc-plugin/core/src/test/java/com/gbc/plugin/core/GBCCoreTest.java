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
}
