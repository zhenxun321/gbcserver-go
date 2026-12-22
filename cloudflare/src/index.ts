import { Hono } from "hono";
import { GbcStoreDO } from "./do/gbc_store";
import { serveMedia } from "./media/store";
import { handlePublicPluginRequest } from "./plugin/gateway";
import { registerAdminRoutes } from "./routes/admin";
import { getStore } from "./routes/helpers";
import { registerPlayerRoutes } from "./routes/player";
import type { Env } from "./types";

export { GbcStoreDO };

const PROTECTED_ADMIN_ASSETS = new Set([
  "/admin.html",
  "/admin.css",
  "/admin-config.js",
  "/admin-legacy.js",
  "/admin-tokens.js",
  "/i18n-admin.js",
]);

const BLOCKED_STATIC_PATHS = new Set([
  ...PROTECTED_ADMIN_ASSETS,
  "/embed.go",
]);

const app = new Hono<{ Bindings: Env }>();

// 全局安全响应头
app.use("*", async (c, next) => {
  await next();
  c.header("X-Content-Type-Options", "nosniff");
  c.header("Referrer-Policy", "same-origin");
  c.header("X-Frame-Options", "DENY");
});

// 阻止根路径直接访问受保护的管理后台静态资源与 Go 源码文件（与 Go 版 isProtectedAdminAsset 一致）
app.use("*", async (c, next) => {
  const path = new URL(c.req.url).pathname.toLowerCase();
  if (BLOCKED_STATIC_PATHS.has(path)) {
    return c.text("404 page not found\n", 404);
  }
  await next();
});

// 根路径跳转到玩家登录页（与 Go 版 server.go 保持一致）
app.get("/", (c) => c.redirect("/login.html", 302));

// 公网 HTTPS 插件网关与动态管理入口拦截中间件
app.use("*", async (c, next) => {
  const path = new URL(c.req.url).pathname;
  // 快速放行核心 API 与媒体读取路径，避免多余 DO RPC
  if (
    path === "/healthz" ||
    path === "/api" ||
    path.startsWith("/api/") ||
    path.startsWith("/avatars/") ||
    path.startsWith("/items/")
  ) {
    await next();
    return;
  }

  const store = getStore(c.env);
  const routing = await store.getRoutingConfig();
  if (
    routing.pluginPublicAccessEnabled &&
    (path === routing.pluginPublicPath || path.startsWith(`${routing.pluginPublicPath}/`))
  ) {
    const subPath = path.slice(routing.pluginPublicPath.length) || "/";
    return handlePublicPluginRequest(c.req.raw, subPath, store, routing.pluginPublicRequireHTTPS);
  }

  // 管理后台动态路径映射：<adminPath> -> 302 <adminPath>/，<adminPath>/ -> /admin.html，<adminPath>/<protectedAsset> -> 对应静态资源
  const adminPath = routing.adminPath.replace(/\/+$/, "") || "/admin";
  if (path === adminPath) {
    return c.redirect(`${adminPath}/`, 302);
  }
  if (path === `${adminPath}/`) {
    const targetUrl = new URL("/admin.html", c.req.url);
    return c.env.ASSETS.fetch(new Request(targetUrl, c.req.raw));
  }
  if (path.startsWith(`${adminPath}/`)) {
    const subAsset = path.slice(adminPath.length);
    if (PROTECTED_ADMIN_ASSETS.has(subAsset.toLowerCase())) {
      const targetUrl = new URL(subAsset, c.req.url);
      return c.env.ASSETS.fetch(new Request(targetUrl, c.req.raw));
    }
    return c.text("404 page not found\n", 404);
  }

  await next();
});

// 健康检查
app.on(["GET", "POST"], "/healthz", async (c) => {
  const result = await getStore(c.env).health();
  return c.json(result);
});

// 公共配置（含 deploymentMode 与 mediaMode 供前端自适应）
app.on(["GET", "POST"], "/api/publicConfig", async (c) => {
  const config = await getStore(c.env).getPublicConfig();
  return c.json(config);
});

// 媒体资源读取（R2 优先 / SQLite BLOB 回退 + Cache API 缓存）
app.get("/avatars/:filename", async (c) => {
  const ctx = (() => {
    try {
      return c.executionCtx;
    } catch {
      return undefined;
    }
  })();
  return serveMedia(c.req.raw, c.env, getStore(c.env), "avatar", c.req.param("filename"), ctx);
});

app.get("/items/:filename", async (c) => {
  const ctx = (() => {
    try {
      return c.executionCtx;
    } catch {
      return undefined;
    }
  })();
  return serveMedia(c.req.raw, c.env, getStore(c.env), "item", c.req.param("filename"), ctx);
});

// 挂载全量玩家门户与管理后台路由
registerPlayerRoutes(app);
registerAdminRoutes(app);

// 兜底：回退到 Workers Static Assets（source/web）
app.all("*", async (c) => {
  return c.env.ASSETS.fetch(c.req.raw);
});

export default {
  fetch: app.fetch,
  async scheduled(_controller: ScheduledController, env: Env, ctx: ExecutionContext): Promise<void> {
    const store = getStore(env);
    ctx.waitUntil(store.runMaintenance(Date.now()));
  },
} satisfies ExportedHandler<Env>;
