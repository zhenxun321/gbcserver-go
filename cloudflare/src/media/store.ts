import { sha256Hex } from "../auth/crypto";
import type { GbcStoreDO } from "../do/gbc_store";
import type { Env } from "../types";

export type MediaKind = "avatar" | "item";

export const SQLITE_AVATAR_MAX_BYTES = 256 * 1024;
export const SQLITE_ITEM_MAX_BYTES = 512 * 1024;
export const R2_AVATAR_MAX_BYTES = 2 * 1024 * 1024;
export const R2_ITEM_MAX_BYTES = 4 * 1024 * 1024;

const SAFE_FILENAME_PATTERN = /^[A-Za-z0-9_.-]{1,128}$/;

export function isR2Enabled(env: Env): boolean {
  return Boolean(env.MEDIA_BUCKET);
}

export function getMediaLimits(env: Env): {
  mode: "r2" | "sqlite-blob";
  maxAvatarBytes: number;
  maxItemImageBytes: number;
} {
  if (env.MEDIA_BUCKET) {
    return {
      mode: "r2",
      maxAvatarBytes: R2_AVATAR_MAX_BYTES,
      maxItemImageBytes: R2_ITEM_MAX_BYTES,
    };
  }
  return {
    mode: "sqlite-blob",
    maxAvatarBytes: SQLITE_AVATAR_MAX_BYTES,
    maxItemImageBytes: SQLITE_ITEM_MAX_BYTES,
  };
}

export function detectImageFormat(bytes: Uint8Array): { contentType: string; ext: string } | null {
  if (bytes.length < 12) return null;
  // PNG: 89 50 4E 47 0D 0A 1A 0A
  if (
    bytes[0] === 0x89 &&
    bytes[1] === 0x50 &&
    bytes[2] === 0x4e &&
    bytes[3] === 0x47 &&
    bytes[4] === 0x0d &&
    bytes[5] === 0x0a &&
    bytes[6] === 0x1a &&
    bytes[7] === 0x0a
  ) {
    return { contentType: "image/png", ext: ".png" };
  }
  // JPEG: FF D8 FF
  if (bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff) {
    return { contentType: "image/jpeg", ext: ".jpg" };
  }
  // WebP: RIFF....WEBP
  if (
    bytes[0] === 0x52 &&
    bytes[1] === 0x49 &&
    bytes[2] === 0x46 &&
    bytes[3] === 0x46 &&
    bytes[8] === 0x57 &&
    bytes[9] === 0x45 &&
    bytes[10] === 0x42 &&
    bytes[11] === 0x50
  ) {
    return { contentType: "image/webp", ext: ".webp" };
  }
  return null;
}

export function isValidMediaFilename(filename: string): boolean {
  if (!filename || filename.includes("..") || filename.includes("/") || filename.includes("\\")) {
    return false;
  }
  return SAFE_FILENAME_PATTERN.test(filename);
}

export function buildMediaKey(kind: MediaKind, filename: string): string {
  return `${kind === "avatar" ? "avatars" : "items"}/${filename}`;
}

export async function playerAvatarPrefix(username: string): Promise<string> {
  const hash = await sha256Hex(username.trim().toLowerCase());
  return `u_${hash.slice(0, 12)}_`;
}

export async function cleanupPlayerAvatars(
  env: Env,
  store: DurableObjectStub<GbcStoreDO>,
  username: string,
  keepFilename: string,
  extraOld?: string | null,
  origin?: string,
): Promise<void> {
  const keep = (keepFilename || "").trim();
  const candidates = new Set<string>();
  const oldClean = (extraOld || "").trim();
  if (oldClean && oldClean !== keep) {
    candidates.add(oldClean);
  }
  const prefix = await playerAvatarPrefix(username);
  const keyPrefix = `avatars/${prefix}`;
  if (env.MEDIA_BUCKET) {
    try {
      const listed = await env.MEDIA_BUCKET.list({ prefix: keyPrefix });
      for (const obj of listed.objects) {
        const name = obj.key.slice("avatars/".length);
        if (name && name !== keep) {
          candidates.add(name);
        }
      }
    } catch {
      // 忽略 R2 列举失败，至少清理 extraOld
    }
  } else {
    try {
      const blobs = await store.listMediaBlobsByPrefix(keyPrefix);
      for (const blob of blobs) {
        const name = blob.key.slice("avatars/".length);
        if (name && name !== keep) {
          candidates.add(name);
        }
      }
    } catch {
      // 忽略 SQLite 列举失败，至少清理 extraOld
    }
  }
  for (const name of candidates) {
    await deleteMedia(env, store, "avatar", name, origin);
  }
}

export async function putMedia(
  env: Env,
  store: DurableObjectStub<GbcStoreDO>,
  kind: MediaKind,
  filename: string,
  contentType: string,
  bytes: Uint8Array,
): Promise<{ ok: boolean; error?: string; mode: "r2" | "sqlite-blob" }> {
  if (!isValidMediaFilename(filename)) {
    return { ok: false, error: "文件名不合法", mode: isR2Enabled(env) ? "r2" : "sqlite-blob" };
  }
  const limits = getMediaLimits(env);
  const maxBytes = kind === "avatar" ? limits.maxAvatarBytes : limits.maxItemImageBytes;
  if (bytes.byteLength === 0) {
    return { ok: false, error: "上传图片不能为空", mode: limits.mode };
  }
  if (bytes.byteLength > maxBytes) {
    const limitKB = Math.round(maxBytes / 1024);
    const hint =
      limits.mode === "sqlite-blob"
        ? `当前为免绑卡 SQLite 内置存储模式，单图上限 ${limitKB} KB（绑定 R2 后可放宽）`
        : `文件过大，上限 ${limitKB} KB`;
    return { ok: false, error: hint, mode: limits.mode };
  }

  const key = buildMediaKey(kind, filename);
  if (env.MEDIA_BUCKET) {
    await env.MEDIA_BUCKET.put(key, bytes, {
      httpMetadata: {
        contentType,
        cacheControl: "public, max-age=31536000, immutable",
      },
    });
    return { ok: true, mode: "r2" };
  }

  const res = await store.putMediaBlob({
    key,
    kind,
    contentType,
    data: bytes,
  });
  if (!res.ok) {
    return { ok: false, error: res.error || "媒体存储失败", mode: "sqlite-blob" };
  }
  return { ok: true, mode: "sqlite-blob" };
}

export async function deleteMedia(
  env: Env,
  store: DurableObjectStub<GbcStoreDO>,
  kind: MediaKind,
  filename: string,
  origin?: string,
): Promise<void> {
  if (!isValidMediaFilename(filename)) return;
  const key = buildMediaKey(kind, filename);
  if (origin) {
    const cache = typeof caches !== "undefined" ? (caches as unknown as { default?: Cache }).default : undefined;
    if (cache) {
      try {
        await cache.delete(new Request(`${origin}/${key}`, { method: "GET" }));
      } catch {
        // 忽略缓存清理失败
      }
    }
  }
  if (env.MEDIA_BUCKET) {
    try {
      await env.MEDIA_BUCKET.delete(key);
    } catch {
      // 忽略清理失败
    }
    return;
  }
  try {
    await store.deleteMediaBlob(key);
  } catch {
    // 忽略清理失败
  }
}

export async function serveMedia(
  req: Request,
  env: Env,
  store: DurableObjectStub<GbcStoreDO>,
  kind: MediaKind,
  filename: string,
  ctx?: { waitUntil(promise: Promise<unknown>): void },
): Promise<Response> {
  if (!isValidMediaFilename(filename)) {
    return new Response("Not Found", { status: 404 });
  }

  const cacheKey = new Request(req.url, { method: "GET" });
  const cache = typeof caches !== "undefined" ? (caches as unknown as { default?: Cache }).default : undefined;
  if (cache && req.method === "GET") {
    try {
      const cached = await cache.match(cacheKey);
      if (cached) return cached;
    } catch {
      // 某些本地测试环境中 Cache API 可能不可用
    }
  }

  const key = buildMediaKey(kind, filename);
  let body: Uint8Array | null = null;
  let contentType = "application/octet-stream";
  let etag = "";

  if (env.MEDIA_BUCKET) {
    const obj = await env.MEDIA_BUCKET.get(key);
    if (obj) {
      body = new Uint8Array(await obj.arrayBuffer());
      contentType = obj.httpMetadata?.contentType || "application/octet-stream";
      etag = obj.httpEtag || "";
    }
  } else {
    const blob = await store.getMediaBlob(key);
    if (blob) {
      body = blob.data;
      contentType = blob.contentType;
      etag = `"${(await sha256Hex(`${key}:${blob.updatedAt}:${blob.sizeBytes}`)).slice(0, 16)}"`;
    }
  }

  if (!body) {
    return new Response("Not Found", { status: 404 });
  }

  if (etag && req.headers.get("If-None-Match") === etag) {
    return new Response(null, {
      status: 304,
      headers: {
        ETag: etag,
        "Cache-Control": "public, max-age=31536000, immutable",
      },
    });
  }

  const response = new Response(body, {
    status: 200,
    headers: {
      "Content-Type": contentType,
      "Content-Length": String(body.byteLength),
      "Cache-Control": "public, max-age=31536000, immutable",
      "X-Content-Type-Options": "nosniff",
      ...(etag ? { ETag: etag } : {}),
    },
  });

  if (cache && req.method === "GET") {
    const putPromise = cache.put(cacheKey, response.clone()).catch(() => {});
    if (ctx) {
      ctx.waitUntil(putPromise);
    } else {
      await putPromise;
    }
  }

  return response;
}
