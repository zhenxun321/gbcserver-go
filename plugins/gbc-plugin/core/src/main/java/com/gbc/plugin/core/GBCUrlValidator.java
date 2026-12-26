package com.gbc.plugin.core;

import java.net.InetAddress;
import java.net.URI;
import java.net.UnknownHostException;

/**
 * 校验 api-url 安全策略（回环/私网允许 HTTP/HTTPS，公网 IP 与域名强制 HTTPS）及令牌占位符检查。
 */
public final class GBCUrlValidator {
    private GBCUrlValidator() {
    }

    public static URI validateApiUrl(String value) {
        try {
            String trimmed = value == null ? "" : value.trim();
            while (trimmed.endsWith("/")) {
                trimmed = trimmed.substring(0, trimmed.length() - 1);
            }
            if (trimmed.isEmpty()) {
                throw new IllegalArgumentException("api-url 不能为空。");
            }
            URI uri = URI.create(trimmed);
            String scheme = uri.getScheme();
            String host = uri.getHost();
            if (host == null || host.trim().isEmpty() || uri.getUserInfo() != null
                    || uri.getQuery() != null || uri.getFragment() != null) {
                throw new IllegalArgumentException("api-url 配置不合法。");
            }
            String path = uri.getPath();
            if (path != null && (path.contains("..") || path.contains("\\"))) {
                throw new IllegalArgumentException("api-url 路径不能包含 .. 或反斜杠。");
            }
            if (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme)) {
                throw new IllegalArgumentException("api-url 只支持 HTTP 或 HTTPS。");
            }

            String addressText = host;
            if (addressText.startsWith("[") && addressText.endsWith("]")) {
                addressText = addressText.substring(1, addressText.length() - 1);
            }
            if ("localhost".equalsIgnoreCase(addressText)) {
                return uri;
            }
            if (isIPv4Literal(addressText) || isIPv6Literal(addressText)) {
                InetAddress address = InetAddress.getByName(addressText);
                if (isPrivateAddress(address)) {
                    return uri;
                }
                if (!"https".equalsIgnoreCase(scheme)) {
                    throw new IllegalArgumentException("公网 IP 模式的 api-url 必须使用 HTTPS。");
                }
                return uri;
            }
            if (!"https".equalsIgnoreCase(scheme)) {
                throw new IllegalArgumentException("跨网/域名模式的 api-url 必须使用 HTTPS（例如 https://your-domain.com/plugin-api）。");
            }
            return uri;
        } catch (UnknownHostException exception) {
            throw new IllegalArgumentException("GBCPlugin api-url 地址无法解析。", exception);
        }
    }

    public static URI resolveEndpoint(URI apiBase, String relativePath) {
        String base = apiBase.toString();
        while (base.endsWith("/")) {
            base = base.substring(0, base.length() - 1);
        }
        String suffix = relativePath.startsWith("/") ? relativePath : "/" + relativePath;
        return URI.create(base + suffix);
    }

    public static boolean isPlaceholderToken(String token) {
        return "DEFAULT_TOKEN".equalsIgnoreCase(token)
                || "CHANGE_ME".equalsIgnoreCase(token);
    }

    public static boolean isBlank(String value) {
        return value == null || value.trim().isEmpty();
    }

    public static boolean isIPv4Literal(String value) {
        String[] octets = value.split("\\.", -1);
        if (octets.length != 4) {
            return false;
        }
        for (String octet : octets) {
            if (octet.isEmpty() || (octet.length() > 1 && octet.startsWith("0"))) {
                return false;
            }
            try {
                int parsed = Integer.parseInt(octet);
                if (parsed < 0 || parsed > 255) {
                    return false;
                }
            } catch (NumberFormatException exception) {
                return false;
            }
        }
        return true;
    }

    public static boolean isIPv6Literal(String value) {
        if (value.indexOf(':') < 0 || !value.matches("[0-9a-fA-F:]+")) {
            return false;
        }
        int compression = value.indexOf("::");
        if (compression >= 0 && value.indexOf("::", compression + 1) >= 0) {
            return false;
        }
        String[] groups = value.split(":", -1);
        int groupCount = 0;
        for (String group : groups) {
            if (group.isEmpty()) {
                continue;
            }
            if (group.length() > 4) {
                return false;
            }
            groupCount++;
        }
        if (compression < 0) {
            return groups.length == 8 && groupCount == 8;
        }
        return groupCount < 8;
    }

    public static boolean isPrivateAddress(InetAddress address) {
        if (address.isLoopbackAddress() || address.isLinkLocalAddress()) {
            return true;
        }
        byte[] bytes = address.getAddress();
        if (bytes.length == 4) {
            int first = bytes[0] & 0xff;
            int second = bytes[1] & 0xff;
            return first == 10
                    || (first == 172 && second >= 16 && second <= 31)
                    || (first == 192 && second == 168);
        }
        if (bytes.length == 16) {
            return (bytes[0] & 0xfe) == 0xfc;
        }
        return false;
    }
}
