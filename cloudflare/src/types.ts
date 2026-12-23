import type { GbcStoreDO } from "./do/gbc_store";

export interface Env {
  GBC_STORE: DurableObjectNamespace<GbcStoreDO>;
  ASSETS: Fetcher;
  MEDIA_BUCKET?: R2Bucket;
  ADMIN_SETUP_TOKEN?: string;
  APP_VERSION?: string;
  CF_DEPLOY_HOOK_URL?: string;
  CF_GITHUB_REPO?: string;
  CF_GITHUB_BRANCH?: string;
  CF_GITHUB_TOKEN?: string;
}

export type PluginScope = "whitelist" | "coupon.redeem" | "all";

export interface ServerRecord {
  serverId: string;
  name: string;
  description: string;
  enabled: boolean;
  sortOrder: number;
  allowedCidrs: string;
  createdAt: number;
  updatedAt: number;
}

export interface PluginTokenRecord {
  token_id: string;
  server_id: string;
  scope: PluginScope;
  created_at: number;
  expires_at?: number | null;
  revoked_at?: number | null;
}

export interface IssuedPluginToken {
  token_id: string;
  server_id: string;
  scope: PluginScope;
  secret: string;
  expires_at?: string | null;
}

export interface CouponReward {
  itemId: string;
  amount: number;
}

export interface CouponResult {
  accepted: boolean;
  message: string;
  items: CouponReward[];
  httpStatus: number;
}

export interface NodeStatus {
  serverId: string;
  online: boolean;
  transport: "public";
  serverVersion: string;
  pluginVersion: string;
  heartbeatIntervalSeconds: number;
  onlinePlayers: number;
  lastRemoteIp: string;
  lastEvent: string;
  lastSeenAt: number;
  multiIpConflict: boolean;
  recentIps: string[];
}

export interface DailyQuotaSnapshot {
  date: string;
  requests: number;
  estimatedWrites: number;
  freeRequestLimit: number;
  freeWriteLimit: number;
}
