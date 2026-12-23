/**
 * 零依赖跨端完整备份 ZIP 编解码模块（Cloudflare Workers 原生实现）。
 * 与 gbcserver-go v1.1.5+ 导出/导入格式 100% 互通：
 * - 导出：manifest.json + data.json + avatars/* + shop_images/*
 * - 导入：兼容 Go 导出的完整备份 ZIP（含 gbcserver.db + data.json）、CF 导出的完整备份 ZIP、或裸 .json 快照
 */

export const BACKUP_MANIFEST_ENTRY = "manifest.json";
export const BACKUP_DATA_ENTRY = "data.json";
export const BACKUP_AVATARS_PREFIX = "avatars/";
export const BACKUP_SHOP_IMAGES_PREFIX = "shop_images/";
export const BACKUP_FORMAT_VERSION = 1;

export const MAX_IMPORT_ARCHIVE_BYTES = 128 * 1024 * 1024;
export const MAX_IMPORT_SINGLE_FILE_BYTES = 64 * 1024 * 1024;
export const MAX_IMPORT_ENTRY_COUNT = 20000;

export const PORTABLE_BACKUP_TABLES = [
  "schema_migrations",
  "servers",
  "server_item_catalogs",
  "users",
  "sign_accounts",
  "sign_history",
  "user_server_stats",
  "shop_items",
  "coupons",
  "coupon_items",
  "coupon_usages",
  "plugin_tokens",
  "ports",
  "app_config",
  "status_samples",
  "status_alert_state",
] as const;

export type PortableRow = Record<string, string | number | null>;

export interface PortableBackupData {
  formatVersion: number;
  schemaVersion: string;
  appVersion?: string;
  exportedAt: number;
  tables: Record<string, PortableRow[]>;
}

export interface BackupManifest {
  formatVersion: number;
  appVersion: string;
  schemaVersion: string;
  createdAt: number;
  includesMedia: boolean;
  includesPortableData?: boolean;
  avatarCount: number;
  shopItemCount: number;
}

export interface BackupZipEntryInput {
  name: string;
  data: Uint8Array;
  modTime?: Date;
}

export interface ParsedBackupArchive {
  manifest: BackupManifest | null;
  portableData: PortableBackupData;
  avatars: Array<{ filename: string; data: Uint8Array }>;
  shopImages: Array<{ filename: string; data: Uint8Array }>;
}

const CRC32_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i;
    for (let j = 0; j < 8; j++) {
      c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    }
    table[i] = c >>> 0;
  }
  return table;
})();

function crc32(data: Uint8Array): number {
  let crc = 0xffffffff;
  for (let i = 0; i < data.length; i++) {
    crc = (CRC32_TABLE[(crc ^ (data[i] ?? 0)) & 0xff] ?? 0) ^ (crc >>> 8);
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function toDosDateTime(date: Date): { dosTime: number; dosDate: number } {
  const y = Math.max(1980, date.getUTCFullYear());
  const mo = date.getUTCMonth() + 1;
  const d = date.getUTCDate();
  const h = date.getUTCHours();
  const mi = date.getUTCMinutes();
  const s = Math.floor(date.getUTCSeconds() / 2);
  return {
    dosTime: ((h & 0x1f) << 11) | ((mi & 0x3f) << 5) | (s & 0x1f),
    dosDate: (((y - 1980) & 0x7f) << 9) | ((mo & 0x0f) << 5) | (d & 0x1f),
  };
}

function isSafeFlatMediaName(name: string): boolean {
  if (!name || name === "." || name === ".." || name.length > 180) return false;
  if (name.startsWith(".") || name.includes("/") || name.includes("\\") || name.includes("..")) return false;
  for (let i = 0; i < name.length; i++) {
    const code = name.charCodeAt(i);
    if (code < 32 || code === 127) return false;
  }
  return true;
}

function normalizeZipEntryName(rawName: string): string | null {
  const cleaned = rawName.replaceAll("\\", "/").replace(/^\.\//, "");
  if (!cleaned || cleaned === "." || cleaned.startsWith("/") || cleaned.startsWith("../") || cleaned.includes("/../")) {
    return null;
  }
  return cleaned;
}

/**
 * 构建标准 STORE 模式 ZIP 字节流（零额外 CPU 开销，兼容 Go archive/zip 与所有主流解压工具）。
 */
export function buildZipArchive(entries: BackupZipEntryInput[]): Uint8Array {
  const encoder = new TextEncoder();
  const localParts: Uint8Array[] = [];
  const centralParts: Uint8Array[] = [];
  let offset = 0;

  for (const entry of entries) {
    const nameBytes = encoder.encode(entry.name);
    const data = entry.data;
    const sum = crc32(data);
    const { dosTime, dosDate } = toDosDateTime(entry.modTime ?? new Date());

    // Local file header (30 bytes + name)
    const localHeader = new Uint8Array(30 + nameBytes.length);
    const lv = new DataView(localHeader.buffer);
    lv.setUint32(0, 0x04034b50, true); // signature
    lv.setUint16(4, 20, true); // version needed
    lv.setUint16(6, 0x0800, true); // UTF-8 flag
    lv.setUint16(8, 0, true); // compression: STORE
    lv.setUint16(10, dosTime, true);
    lv.setUint16(12, dosDate, true);
    lv.setUint32(14, sum, true);
    lv.setUint32(18, data.length, true);
    lv.setUint32(22, data.length, true);
    lv.setUint16(26, nameBytes.length, true);
    lv.setUint16(28, 0, true);
    localHeader.set(nameBytes, 30);

    localParts.push(localHeader, data);

    // Central directory header (46 bytes + name)
    const centralHeader = new Uint8Array(46 + nameBytes.length);
    const cv = new DataView(centralHeader.buffer);
    cv.setUint32(0, 0x02014b50, true); // signature
    cv.setUint16(4, 20, true); // version made by
    cv.setUint16(6, 20, true); // version needed
    cv.setUint16(8, 0x0800, true); // UTF-8 flag
    cv.setUint16(10, 0, true); // compression: STORE
    cv.setUint16(12, dosTime, true);
    cv.setUint16(14, dosDate, true);
    cv.setUint32(16, sum, true);
    cv.setUint32(20, data.length, true);
    cv.setUint32(24, data.length, true);
    cv.setUint16(28, nameBytes.length, true);
    cv.setUint16(30, 0, true); // extra length
    cv.setUint16(32, 0, true); // comment length
    cv.setUint16(34, 0, true); // disk number
    cv.setUint16(36, 0, true); // internal attrs
    cv.setUint32(38, 0, true); // external attrs
    cv.setUint32(42, offset, true); // local header offset
    centralHeader.set(nameBytes, 46);

    centralParts.push(centralHeader);
    offset += localHeader.length + data.length;
  }

  const centralSize = centralParts.reduce((acc, part) => acc + part.length, 0);
  const eocd = new Uint8Array(22);
  const ev = new DataView(eocd.buffer);
  ev.setUint32(0, 0x06054b50, true);
  ev.setUint16(4, 0, true);
  ev.setUint16(6, 0, true);
  ev.setUint16(8, entries.length, true);
  ev.setUint16(10, entries.length, true);
  ev.setUint32(12, centralSize, true);
  ev.setUint32(16, offset, true);
  ev.setUint16(20, 0, true);

  const totalLen = offset + centralSize + eocd.length;
  const out = new Uint8Array(totalLen);
  let pos = 0;
  for (const part of localParts) {
    out.set(part, pos);
    pos += part.length;
  }
  for (const part of centralParts) {
    out.set(part, pos);
    pos += part.length;
  }
  out.set(eocd, pos);
  return out;
}

async function inflateRawBounded(compressed: Uint8Array, limitBytes: number): Promise<Uint8Array> {
  const ds = new DecompressionStream("deflate-raw");
  const writer = ds.writable.getWriter();
  const writePromise = writer.write(compressed).then(() => writer.close());
  const reader = ds.readable.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value) {
        total += value.byteLength;
        if (total > limitBytes) {
          throw new Error("解压后的单个文件超过大小上限");
        }
        chunks.push(value);
      }
    }
  } finally {
    await writePromise.catch(() => {});
  }
  const merged = new Uint8Array(total);
  let pos = 0;
  for (const chunk of chunks) {
    merged.set(chunk, pos);
    pos += chunk.byteLength;
  }
  return merged;
}

function findEocdOffset(bytes: Uint8Array): number {
  const minOffset = Math.max(0, bytes.length - 65557);
  for (let i = bytes.length - 22; i >= minOffset; i--) {
    if (
      bytes[i] === 0x50 &&
      bytes[i + 1] === 0x4b &&
      bytes[i + 2] === 0x05 &&
      bytes[i + 3] === 0x06
    ) {
      return i;
    }
  }
  return -1;
}

/**
 * 解析 ZIP 或裸 JSON 备份包。
 */
export async function parseBackupArchive(bytes: Uint8Array): Promise<ParsedBackupArchive> {
  if (bytes.byteLength === 0 || bytes.byteLength > MAX_IMPORT_ARCHIVE_BYTES) {
    throw new Error("导入文件为空或超过大小上限");
  }

  // 检查是否为裸 JSON 快照（以 { 开头）
  let firstNonWs = 0;
  while (
    firstNonWs < bytes.length &&
    (bytes[firstNonWs] === 0x20 ||
      bytes[firstNonWs] === 0x09 ||
      bytes[firstNonWs] === 0x0a ||
      bytes[firstNonWs] === 0x0d)
  ) {
    firstNonWs++;
  }
  if (bytes[firstNonWs] === 0x7b /* '{' */) {
    const text = new TextDecoder().decode(bytes);
    const portableData = validatePortableBackupData(JSON.parse(text));
    return { manifest: null, portableData, avatars: [], shopImages: [] };
  }

  // 检查是否为 ZIP
  const isZip =
    bytes.length >= 4 &&
    bytes[0] === 0x50 &&
    bytes[1] === 0x4b &&
    (bytes[2] === 0x03 || bytes[2] === 0x05 || bytes[2] === 0x07);
  if (!isZip) {
    throw new Error("不支持的备份文件格式；Cloudflare Workers 版支持包含 data.json 的 .zip 完整备份包或裸 .json 快照");
  }

  const eocdOffset = findEocdOffset(bytes);
  if (eocdOffset < 0) {
    throw new Error("ZIP 备份文件已损坏（缺少目录尾记录）");
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const entryCount = view.getUint16(eocdOffset + 10, true);
  const centralDirOffset = view.getUint32(eocdOffset + 16, true);
  if (entryCount === 0 || entryCount > MAX_IMPORT_ENTRY_COUNT) {
    throw new Error("ZIP 备份包条目数量异常");
  }

  const decoder = new TextDecoder();
  let cursor = centralDirOffset;
  let totalExtracted = 0;
  let manifest: BackupManifest | null = null;
  let portableData: PortableBackupData | null = null;
  let hasBinarySQLiteOnly = false;
  const avatars: Array<{ filename: string; data: Uint8Array }> = [];
  const shopImages: Array<{ filename: string; data: Uint8Array }> = [];

  for (let i = 0; i < entryCount; i++) {
    if (cursor + 46 > bytes.length) {
      throw new Error("ZIP 中央目录损坏");
    }
    const sig = view.getUint32(cursor, true);
    if (sig !== 0x02014b50) {
      throw new Error("ZIP 中央目录签名无效");
    }
    const method = view.getUint16(cursor + 10, true);
    const compressedSize = view.getUint32(cursor + 20, true);
    const uncompressedSize = view.getUint32(cursor + 24, true);
    const nameLen = view.getUint16(cursor + 28, true);
    const extraLen = view.getUint16(cursor + 30, true);
    const commentLen = view.getUint16(cursor + 32, true);
    const localHeaderOffset = view.getUint32(cursor + 42, true);

    const rawName = decoder.decode(bytes.subarray(cursor + 46, cursor + 46 + nameLen));
    cursor += 46 + nameLen + extraLen + commentLen;

    if (rawName.endsWith("/")) continue;
    const name = normalizeZipEntryName(rawName);
    if (!name) {
      throw new Error(`备份压缩包包含非法路径: ${rawName}`);
    }

    if (name === "gbcserver.db") {
      hasBinarySQLiteOnly = true;
      continue;
    }

    const needRead =
      name === BACKUP_MANIFEST_ENTRY ||
      name === BACKUP_DATA_ENTRY ||
      name.startsWith(BACKUP_AVATARS_PREFIX) ||
      name.startsWith(BACKUP_SHOP_IMAGES_PREFIX);
    if (!needRead) continue;

    if (uncompressedSize > MAX_IMPORT_SINGLE_FILE_BYTES) {
      throw new Error(`备份条目超过单个文件大小上限: ${name}`);
    }
    if (localHeaderOffset + 30 > bytes.length || view.getUint32(localHeaderOffset, true) !== 0x04034b50) {
      throw new Error(`ZIP 本地文件头损坏: ${name}`);
    }
    const localNameLen = view.getUint16(localHeaderOffset + 26, true);
    const localExtraLen = view.getUint16(localHeaderOffset + 28, true);
    const dataStart = localHeaderOffset + 30 + localNameLen + localExtraLen;
    const dataEnd = dataStart + compressedSize;
    if (dataEnd > bytes.length) {
      throw new Error(`ZIP 文件数据越界: ${name}`);
    }
    const rawData = bytes.subarray(dataStart, dataEnd);
    let fileBytes: Uint8Array;
    if (method === 0) {
      fileBytes = rawData.slice();
    } else if (method === 8) {
      fileBytes = await inflateRawBounded(rawData, MAX_IMPORT_SINGLE_FILE_BYTES);
    } else {
      throw new Error(`不支持的 ZIP 压缩算法 (${method}): ${name}`);
    }

    totalExtracted += fileBytes.byteLength;
    if (totalExtracted > MAX_IMPORT_ARCHIVE_BYTES) {
      throw new Error("备份解压总大小超过上限");
    }

    if (name === BACKUP_MANIFEST_ENTRY) {
      try {
        manifest = JSON.parse(decoder.decode(fileBytes)) as BackupManifest;
      } catch {
        manifest = null;
      }
    } else if (name === BACKUP_DATA_ENTRY) {
      portableData = validatePortableBackupData(JSON.parse(decoder.decode(fileBytes)));
    } else if (name.startsWith(BACKUP_AVATARS_PREFIX)) {
      const base = name.slice(BACKUP_AVATARS_PREFIX.length);
      if (isSafeFlatMediaName(base)) {
        avatars.push({ filename: base, data: fileBytes });
      }
    } else if (name.startsWith(BACKUP_SHOP_IMAGES_PREFIX)) {
      const base = name.slice(BACKUP_SHOP_IMAGES_PREFIX.length);
      if (isSafeFlatMediaName(base)) {
        shopImages.push({ filename: base, data: fileBytes });
      }
    }
  }

  if (!portableData) {
    if (hasBinarySQLiteOnly) {
      throw new Error("该旧版备份仅包含 gbcserver.db 二进制文件；请使用 gbcserver-go v1.1.5+ 重新导出（内含跨端 data.json）后再导入 Cloudflare Workers 版");
    }
    throw new Error("备份压缩包中缺少 data.json 跨端数据快照");
  }

  return { manifest, portableData, avatars, shopImages };
}

function validatePortableBackupData(raw: unknown): PortableBackupData {
  if (!raw || typeof raw !== "object") {
    throw new Error("data.json 格式无效");
  }
  const obj = raw as Partial<PortableBackupData>;
  if (!obj.tables || typeof obj.tables !== "object") {
    throw new Error("data.json 缺少 tables 字段");
  }
  return {
    formatVersion: typeof obj.formatVersion === "number" ? obj.formatVersion : BACKUP_FORMAT_VERSION,
    schemaVersion: typeof obj.schemaVersion === "string" ? obj.schemaVersion : "",
    appVersion: typeof obj.appVersion === "string" ? obj.appVersion : "",
    exportedAt: typeof obj.exportedAt === "number" ? obj.exportedAt : Date.now(),
    tables: obj.tables as Record<string, PortableRow[]>,
  };
}
