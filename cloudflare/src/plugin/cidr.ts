export interface CidrPrefix {
  version: 4 | 6;
  value: bigint;
  bits: number;
}

function parseIPv4(ip: string): bigint | null {
  const parts = ip.split(".");
  if (parts.length !== 4) return null;
  let result = 0n;
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return null;
    const n = Number(part);
    if (n < 0 || n > 255) return null;
    result = (result << 8n) | BigInt(n);
  }
  return result;
}

function parseIPv6(ip: string): bigint | null {
  let clean = ip.toLowerCase();
  if (clean.startsWith("[") && clean.endsWith("]")) {
    clean = clean.slice(1, -1);
  }
  const zoneIdx = clean.indexOf("%");
  if (zoneIdx !== -1) {
    clean = clean.slice(0, zoneIdx);
  }
  // 处理 IPv4 映射地址 (e.g. ::ffff:192.0.2.1)
  const lastColon = clean.lastIndexOf(":");
  if (lastColon !== -1 && clean.slice(lastColon + 1).includes(".")) {
    const v4 = parseIPv4(clean.slice(lastColon + 1));
    if (v4 === null) return null;
    const hi = Number((v4 >> 16n) & 0xffffn).toString(16);
    const lo = Number(v4 & 0xffffn).toString(16);
    clean = `${clean.slice(0, lastColon)}:${hi}:${lo}`;
  }
  const doubleColonParts = clean.split("::");
  if (doubleColonParts.length > 2) return null;
  const left = doubleColonParts[0] ? doubleColonParts[0].split(":") : [];
  const right = doubleColonParts.length === 2 && doubleColonParts[1] ? doubleColonParts[1].split(":") : [];
  const missing = 8 - (left.length + right.length);
  if (doubleColonParts.length === 1 && missing !== 0) return null;
  if (doubleColonParts.length === 2 && missing < 0) return null;
  const groups = [...left, ...Array<string>(Math.max(0, missing)).fill("0"), ...right];
  if (groups.length !== 8) return null;
  let result = 0n;
  for (const g of groups) {
    if (!/^[0-9a-f]{1,4}$/.test(g)) return null;
    result = (result << 16n) | BigInt(parseInt(g, 16));
  }
  return result;
}

export function parseIP(raw: string): { version: 4 | 6; value: bigint } | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const v4 = parseIPv4(trimmed);
  if (v4 !== null) return { version: 4, value: v4 };
  const v6 = parseIPv6(trimmed);
  if (v6 !== null) {
    // ::ffff:0:0/96 归一化为 IPv4
    if ((v6 >> 32n) === 0xffffn) {
      return { version: 4, value: v6 & 0xffffffffn };
    }
    return { version: 6, value: v6 };
  }
  return null;
}

export function parseAllowedCidrs(raw: string): { ok: true; prefixes: CidrPrefix[] } | { ok: false; error: string } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true, prefixes: [] };
  const prefixes: CidrPrefix[] = [];
  for (const token of trimmed.split(",").map((s) => s.trim()).filter(Boolean)) {
    const slashIdx = token.indexOf("/");
    if (slashIdx !== -1) {
      const ipPart = token.slice(0, slashIdx).trim();
      const bitsStr = token.slice(slashIdx + 1).trim();
      const parsed = parseIP(ipPart);
      if (!parsed || !/^\d{1,3}$/.test(bitsStr)) {
        return { ok: false, error: `无效的 CIDR: ${token}` };
      }
      const bits = Number(bitsStr);
      const maxBits = parsed.version === 4 ? 32 : 128;
      if (bits < 0 || bits > maxBits) {
        return { ok: false, error: `无效的 CIDR 掩码长度: ${token}` };
      }
      prefixes.push({ version: parsed.version, value: parsed.value, bits });
    } else {
      const parsed = parseIP(token);
      if (!parsed) {
        return { ok: false, error: `无效的 IP 地址: ${token}` };
      }
      prefixes.push({ version: parsed.version, value: parsed.value, bits: parsed.version === 4 ? 32 : 128 });
    }
  }
  return { ok: true, prefixes };
}

export function ipMatchesPrefixes(clientIp: string, prefixes: CidrPrefix[]): boolean {
  if (prefixes.length === 0) return true;
  const parsed = parseIP(clientIp);
  if (!parsed) return false;
  for (const prefix of prefixes) {
    if (prefix.version !== parsed.version) continue;
    const totalBits = prefix.version === 4 ? 32n : 128n;
    const shift = totalBits - BigInt(prefix.bits);
    if ((parsed.value >> shift) === (prefix.value >> shift)) {
      return true;
    }
  }
  return false;
}
