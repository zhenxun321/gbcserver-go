package com.gbc.plugin.core;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * 零依赖轻量级 config.yml 读取器与默认模板写入器，
 * 让 Sponge 版与 Bukkit 版共用完全一致的 config.yml 配置格式（可直接粘贴 Go 管理端生成的配置片段）。
 */
public final class SimpleYamlConfig {
    public static final String DEFAULT_CONFIG_YAML =
            "# GBCPlugin 统一插件配置\n"
            + "# 同机/内网直连示例（允许 HTTP 或 HTTPS）：http://127.0.0.1:18094\n"
            + "# 跨网/异地节点统一控制台示例（公网或域名强制 HTTPS，可带自定义路径前缀）：https://your-domain.com/plugin-api\n"
            + "api-url: \"http://127.0.0.1:18094\"\n"
            + "# 推荐使用 scope=all 的统一令牌；若只启用单个模块，也可填写对应的 whitelist 或 coupon.redeem 令牌。\n"
            + "plugin-token: \"CHANGE_ME\"\n"
            + "request-timeout-seconds: 3\n"
            + "\n"
            + "# 模块开关：可按需独立启停白名单同步与兑换码功能\n"
            + "modules:\n"
            + "  whitelist:\n"
            + "    enabled: true\n"
            + "    heartbeat-interval-seconds: 30\n"
            + "  coupon:\n"
            + "    enabled: true\n"
            + "    max-item-amount: 2304\n";

    private SimpleYamlConfig() {
    }

    public static void ensureDefaultConfig(Path dataDir) throws IOException {
        Files.createDirectories(dataDir);
        Path configFile = dataDir.resolve("config.yml");
        if (!Files.exists(configFile)) {
            Files.write(configFile, DEFAULT_CONFIG_YAML.getBytes(StandardCharsets.UTF_8));
        }
    }

    public static GBCModels.ConfigValues loadFromFile(Path configFile) throws IOException {
        if (!Files.isRegularFile(configFile)) {
            return new GBCModels.ConfigValues(true, true, "http://127.0.0.1:18094", "", 3L, 2304, 30L);
        }
        List<String> lines = Files.readAllLines(configFile, StandardCharsets.UTF_8);
        Map<String, String> flat = parseFlatMap(lines);
        boolean whitelistEnabled = parseBool(flat.get("modules.whitelist.enabled"), true);
        boolean couponEnabled = parseBool(flat.get("modules.coupon.enabled"), true);
        String apiUrl = flat.containsKey("api-url") ? flat.get("api-url") : "http://127.0.0.1:18094";
        String pluginToken = flat.containsKey("plugin-token") ? flat.get("plugin-token") : "";
        long timeoutSeconds = parseLong(flat.get("request-timeout-seconds"), 3L);
        int maxItemAmount = (int) parseLong(flat.get("modules.coupon.max-item-amount"), 2304L);
        long heartbeatIntervalSeconds = parseLong(flat.get("modules.whitelist.heartbeat-interval-seconds"), 30L);
        return new GBCModels.ConfigValues(
                whitelistEnabled,
                couponEnabled,
                apiUrl,
                pluginToken,
                timeoutSeconds,
                maxItemAmount,
                heartbeatIntervalSeconds
        );
    }

    public static Map<String, String> parseFlatMap(List<String> lines) {
        Map<String, String> result = new LinkedHashMap<>();
        List<Integer> indentStack = new ArrayList<>();
        List<String> keyStack = new ArrayList<>();

        for (String rawLine : lines) {
            if (rawLine == null) {
                continue;
            }
            String line = rawLine;
            if (!line.isEmpty() && line.charAt(0) == '\uFEFF') {
                line = line.substring(1);
            }
            int indent = countLeadingSpaces(line);
            String trimmed = line.trim();
            if (trimmed.isEmpty() || trimmed.startsWith("#")) {
                continue;
            }
            int colonIndex = trimmed.indexOf(':');
            if (colonIndex <= 0) {
                continue;
            }
            String key = trimmed.substring(0, colonIndex).trim();
            String valuePart = stripInlineComment(trimmed.substring(colonIndex + 1)).trim();

            while (!indentStack.isEmpty() && indent <= indentStack.get(indentStack.size() - 1)) {
                indentStack.remove(indentStack.size() - 1);
                keyStack.remove(keyStack.size() - 1);
            }

            if (valuePart.isEmpty()) {
                indentStack.add(indent);
                keyStack.add(key);
            } else {
                StringBuilder fullKey = new StringBuilder();
                for (String prefix : keyStack) {
                    fullKey.append(prefix).append('.');
                }
                fullKey.append(key);
                result.put(fullKey.toString(), unquote(valuePart));
            }
        }
        return result;
    }

    private static int countLeadingSpaces(String line) {
        int count = 0;
        for (int i = 0; i < line.length(); i++) {
            char c = line.charAt(i);
            if (c == ' ') {
                count++;
            } else if (c == '\t') {
                count += 2;
            } else {
                break;
            }
        }
        return count;
    }

    private static String stripInlineComment(String raw) {
        boolean inSingle = false;
        boolean inDouble = false;
        for (int i = 0; i < raw.length(); i++) {
            char c = raw.charAt(i);
            if (c == '\'' && !inDouble) {
                inSingle = !inSingle;
            } else if (c == '"' && !inSingle) {
                if (i == 0 || raw.charAt(i - 1) != '\\') {
                    inDouble = !inDouble;
                }
            } else if (c == '#' && !inSingle && !inDouble) {
                if (i == 0 || Character.isWhitespace(raw.charAt(i - 1))) {
                    return raw.substring(0, i);
                }
            }
        }
        return raw;
    }

    private static String unquote(String value) {
        if (value.length() >= 2) {
            char first = value.charAt(0);
            char last = value.charAt(value.length() - 1);
            if ((first == '"' && last == '"') || (first == '\'' && last == '\'')) {
                return value.substring(1, value.length() - 1);
            }
        }
        return value;
    }

    private static boolean parseBool(String raw, boolean fallback) {
        if (GBCUrlValidator.isBlank(raw)) {
            return fallback;
        }
        String normalized = raw.trim().toLowerCase(java.util.Locale.ROOT);
        if ("true".equals(normalized) || "yes".equals(normalized) || "1".equals(normalized)) {
            return true;
        }
        if ("false".equals(normalized) || "no".equals(normalized) || "0".equals(normalized)) {
            return false;
        }
        return fallback;
    }

    private static long parseLong(String raw, long fallback) {
        if (GBCUrlValidator.isBlank(raw)) {
            return fallback;
        }
        try {
            return Long.parseLong(raw.trim());
        } catch (NumberFormatException ignored) {
            return fallback;
        }
    }
}
