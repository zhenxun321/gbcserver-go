package com.gbc.plugin.core;

import com.sun.net.httpserver.Headers;
import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpHandler;
import com.sun.net.httpserver.HttpServer;
import org.json.JSONArray;
import org.json.JSONObject;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

import java.io.IOException;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CopyOnWriteArrayList;

import static org.junit.Assert.*;

/**
 * 跨端共享协议契约回归测试：
 * 读取仓库根目录 contracts/protocol_vectors.json，并驱动真实 GBCEngine 校验 Java 端端点路径与请求头零漂移。
 */
public class ProtocolContractsTest {
    @Rule
    public TemporaryFolder tempFolder = new TemporaryFolder();

    private static final class RecordedRequest {
        final String path;
        final Headers headers;

        RecordedRequest(String path, Headers headers) {
            this.path = path;
            this.headers = headers;
        }
    }

    private static Path locateContractVectors() {
        Path cursor = Paths.get(System.getProperty("user.dir")).toAbsolutePath().normalize();
        for (int i = 0; i < 6 && cursor != null; i++) {
            Path candidate = cursor.resolve("contracts").resolve("protocol_vectors.json");
            if (Files.isRegularFile(candidate)) {
                return candidate;
            }
            cursor = cursor.getParent();
        }
        fail("Unable to locate contracts/protocol_vectors.json from user.dir=" + System.getProperty("user.dir"));
        return null;
    }

    @Test
    public void testJavaEngineMatchesSharedProtocolContracts() throws Exception {
        Path vectorsPath = locateContractVectors();
        JSONObject contracts = new JSONObject(new String(Files.readAllBytes(vectorsPath), StandardCharsets.UTF_8));
        JSONObject pluginProto = contracts.getJSONObject("pluginProtocol");
        String versionHeader = pluginProto.getString("versionHeader");
        String requestIdHeader = pluginProto.getString("requestIdHeader");
        String loginAttemptIdHeader = pluginProto.getString("loginAttemptIdHeader");
        JSONArray expectedEndpoints = pluginProto.getJSONArray("endpoints");

        // 校验兑换码冲突契约字段存在且与服务端一致
        JSONObject conflictSpec = contracts
                .getJSONObject("couponRedemption")
                .getJSONObject("idempotency")
                .getJSONObject("sameRequestIdDifferentPayload");
        assertEquals(409, conflictSpec.getInt("expectedStatus"));
        assertEquals("request_id_conflict", conflictSpec.getString("expectedErrorCode"));

        final List<RecordedRequest> recorded = new CopyOnWriteArrayList<>();
        final Map<String, RecordedRequest> byEndpoint = new ConcurrentHashMap<>();
        final String expectedAttemptId = "attempt-contract-001";

        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/", new HttpHandler() {
            @Override
            public void handle(HttpExchange exchange) throws IOException {
                String path = exchange.getRequestURI().getPath();
                Headers copied = new Headers();
                copied.putAll(exchange.getRequestHeaders());
                RecordedRequest req = new RecordedRequest(path, copied);
                recorded.add(req);
                byEndpoint.put(path, req);

                String body = "{\"ok\":true}";
                if (path.startsWith("/check/")) {
                    long expiresAt = System.currentTimeMillis() + 60_000L;
                    body = "{\"allowed\":true,\"loginAttemptId\":\"" + expectedAttemptId + "\",\"expiresAt\":" + expiresAt + "}";
                } else if (path.startsWith("/join/")) {
                    body = "{\"ok\":true,\"confirmed\":true}";
                } else if ("/api".equals(path)) {
                    body = "{\"success\":true,\"message\":\"ok\",\"items\":[{\"itemId\":\"minecraft:diamond\",\"amount\":2}]}";
                }
                byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
                exchange.getResponseHeaders().set("Content-Type", "application/json; charset=utf-8");
                exchange.sendResponseHeaders(200, bytes.length);
                try (OutputStream out = exchange.getResponseBody()) {
                    out.write(bytes);
                }
            }
        });
        server.start();

        try {
            final int port = server.getAddress().getPort();
            final Path dataDir = tempFolder.newFolder("plugin-data").toPath();
            final UUID playerId = UUID.randomUUID();
            final List<Runnable> scheduledTimers = new ArrayList<>();
            final List<GBCModels.ItemReward> delivered = new ArrayList<>();

            GBCPlatform stubPlatform = new GBCPlatform() {
                @Override
                public String getPluginVersion() {
                    return "1.1.1-test";
                }

                @Override
                public String getServerVersion() {
                    return "Paper 1.21.4";
                }

                @Override
                public Path getDataDir() {
                    return dataDir;
                }

                @Override
                public GBCModels.ConfigValues loadConfig() {
                    return new GBCModels.ConfigValues(
                            true,
                            true,
                            "http://127.0.0.1:" + port,
                            "tok_contract_test",
                            3L,
                            2304,
                            30L
                    );
                }

                @Override
                public void logInfo(String message) {}

                @Override
                public void logWarning(String message) {}

                @Override
                public void logSevere(String message, Throwable error) {}

                @Override
                public void runAsync(Runnable task) {
                    task.run();
                }

                @Override
                public void runSync(Runnable task) {
                    task.run();
                }

                @Override
                public void runPlayerTask(UUID pid, Runnable task) {
                    task.run();
                }

                @Override
                public Runnable runSyncTimer(Runnable task, long delaySeconds, long periodSeconds) {
                    scheduledTimers.add(task);
                    return new Runnable() {
                        @Override
                        public void run() {}
                    };
                }

                @Override
                public boolean isPlayerOnline(UUID pid) {
                    return playerId.equals(pid);
                }

                @Override
                public List<GBCModels.OnlinePlayer> getOnlinePlayers() {
                    return Collections.singletonList(new GBCModels.OnlinePlayer(playerId, "Steve"));
                }

                @Override
                public void sendPlayerMessage(UUID pid, String message) {}

                @Override
                public void kickPlayer(UUID pid, String reason) {
                    fail("Unexpected player kick during contract test: " + reason);
                }

                @Override
                public List<String> collectServerItemIds() {
                    return Collections.singletonList("minecraft:diamond");
                }

                @Override
                public boolean disableVanillaWhitelist() {
                    return false;
                }

                @Override
                public boolean deliverItemRewards(UUID pid, List<GBCModels.ItemReward> rewards) {
                    delivered.addAll(rewards);
                    return true;
                }
            };

            GBCEngine engine = new GBCEngine(stubPlatform);
            assertNull("GBCEngine.start() should succeed", engine.start());

            // 触发心跳定时任务
            for (Runnable timerTask : scheduledTimers) {
                timerTask.run();
            }

            // 驱动白名单预登录 -> 入服确认 -> 兑换码核销 -> 登出上报
            GBCModels.PreLoginDecision decision = engine.onPreLogin(playerId, "Steve", true);
            assertTrue("PreLogin should be allowed", decision.allowed);
            engine.onPlayerJoin(playerId, "Steve");
            engine.handleCouponCommand(playerId, "Steve", "CONTRACT2026");
            engine.onPlayerQuit(playerId, "Steve");
            engine.stop();

            assertEquals("Coupon reward should be delivered", 1, delivered.size());

            // 1. 逐条验证 contracts/protocol_vectors.json 声明的全部插件端点均被真实命中
            for (int i = 0; i < expectedEndpoints.length(); i++) {
                String expectedEp = expectedEndpoints.getString(i);
                boolean matched = false;
                for (RecordedRequest req : recorded) {
                    if (expectedEp.endsWith("/") ? req.path.startsWith(expectedEp) : expectedEp.equals(req.path)) {
                        matched = true;
                        assertEquals("Endpoint " + req.path + " must send " + versionHeader,
                                "1.1.1-test", req.headers.getFirst(versionHeader));
                    }
                }
                assertTrue("Expected contract endpoint not hit by GBCEngine: " + expectedEp, matched);
            }

            // 2. 验证 /join/ 携带 X-Login-Attempt-ID
            RecordedRequest joinReq = byEndpoint.get("/join/Steve");
            assertNotNull("/join/Steve request must be recorded", joinReq);
            assertEquals(expectedAttemptId, joinReq.headers.getFirst(loginAttemptIdHeader));

            // 3. 验证 /api 携带非空 X-Request-ID
            RecordedRequest couponReq = byEndpoint.get("/api");
            assertNotNull("/api request must be recorded", couponReq);
            String reqId = couponReq.headers.getFirst(requestIdHeader);
            assertNotNull("/api must include " + requestIdHeader, reqId);
            assertFalse("/api " + requestIdHeader + " must not be blank", reqId.trim().isEmpty());
        } finally {
            server.stop(0);
        }
    }
}
