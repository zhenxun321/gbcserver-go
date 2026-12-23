import { describe, expect, it } from "vitest";
import {
  BACKUP_AVATARS_PREFIX,
  BACKUP_DATA_ENTRY,
  BACKUP_MANIFEST_ENTRY,
  buildZipArchive,
  parseBackupArchive,
} from "../src/backup/archive";

describe("Cloudflare portable backup archive compatibility", () => {
  it("exports and re-imports a full portable backup ZIP with data.json and media", async () => {
    const encoder = new TextEncoder();
    const fakePng = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4]);
    const payload = {
      formatVersion: 1,
      schemaVersion: "0010_multi_server_l2",
      appVersion: "1.1.5",
      exportedAt: Date.now(),
      tables: {
        users: [
          {
            id: 1,
            name: "Alice",
            name_key: "alice",
            uuid: "00000000-0000-0000-0000-000000000001",
            password_hash: "pbkdf2$test",
            email: "alice@example.com",
            email_key: "alice@example.com",
            status: "active",
            join_date: "2026-01-01",
            online_time_ms: 12000,
            last_login: null,
            avatar_filename: "alice.png",
            created_at: 1700000000000,
            updated_at: 1700000000000,
          },
        ],
      },
    };
    const manifest = {
      formatVersion: 1,
      appVersion: "1.1.5",
      schemaVersion: "0010_multi_server_l2",
      createdAt: Date.now(),
      includesMedia: true,
      includesPortableData: true,
      avatarCount: 1,
      shopItemCount: 0,
    };

    const zipBytes = buildZipArchive([
      { name: "gbcserver.db", data: encoder.encode("SQLite format 3\0dummy-binary") },
      { name: BACKUP_DATA_ENTRY, data: encoder.encode(JSON.stringify(payload)) },
      { name: `${BACKUP_AVATARS_PREFIX}alice.png`, data: fakePng },
      { name: BACKUP_MANIFEST_ENTRY, data: encoder.encode(JSON.stringify(manifest)) },
    ]);

    const parsed = await parseBackupArchive(zipBytes);
    expect(parsed.manifest?.appVersion).toBe("1.1.5");
    expect(parsed.portableData.tables.users).toHaveLength(1);
    expect(parsed.portableData.tables.users?.[0]?.name).toBe("Alice");
    expect(parsed.avatars).toHaveLength(1);
    expect(parsed.avatars[0]?.filename).toBe("alice.png");
    expect(Array.from(parsed.avatars[0]?.data ?? [])).toEqual(Array.from(fakePng));
  });

  it("imports a standalone portable .json snapshot", async () => {
    const raw = JSON.stringify({
      formatVersion: 1,
      schemaVersion: "0010_multi_server_l2",
      exportedAt: Date.now(),
      tables: {
        servers: [{ server_id: "default", name: "Main", description: "", enabled: 1, sort_order: 0, allowed_cidrs: "", created_at: 1, updated_at: 1 }],
      },
    });
    const parsed = await parseBackupArchive(new TextEncoder().encode(raw));
    expect(parsed.manifest).toBeNull();
    expect(parsed.portableData.tables.servers).toHaveLength(1);
  });

  it("rejects legacy DB-only ZIP without data.json with a helpful message", async () => {
    const encoder = new TextEncoder();
    const legacyZip = buildZipArchive([
      { name: "gbcserver.db", data: encoder.encode("SQLite format 3\0legacy") },
    ]);
    await expect(parseBackupArchive(legacyZip)).rejects.toThrow(/v1\.1\.5\+/);
  });
});
