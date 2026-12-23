import { describe, expect, it } from "vitest";
import { compareCloudflareVersions } from "../src/routes/admin";
import { isValidCloudflareDeployHookURL } from "../src/routes/helpers";

describe("Cloudflare manual pull update helpers", () => {
  it("validates official Cloudflare Deploy Hook HTTPS URLs and blocks SSRF hosts", () => {
    expect(
      isValidCloudflareDeployHookURL(
        "https://api.cloudflare.com/client/v4/workers/builds/deploy_hooks/abc123def456",
      ),
    ).toBe(true);
    expect(
      isValidCloudflareDeployHookURL(
        "https://api.cloudflare.com/client/v4/pages/webhooks/deploy_hooks/abc123",
      ),
    ).toBe(true);
    expect(isValidCloudflareDeployHookURL("http://api.cloudflare.com/client/v4/workers/builds/deploy_hooks/abc")).toBe(
      false,
    );
    expect(isValidCloudflareDeployHookURL("https://evil.example.com/client/v4/workers/builds/deploy_hooks/abc")).toBe(
      false,
    );
    expect(isValidCloudflareDeployHookURL("https://api.cloudflare.com/other/path")).toBe(false);
    expect(isValidCloudflareDeployHookURL("")).toBe(false);
  });

  it("compares core semver and -cf.N revisions accurately", () => {
    expect(compareCloudflareVersions("1.1.5-cf.2", "1.1.5-cf.1")).toBe(1);
    expect(compareCloudflareVersions("1.1.5-cf.1", "1.1.5-cf.1")).toBe(0);
    expect(compareCloudflareVersions("1.1.5-cf.1", "1.1.5-cf.2")).toBe(-1);
    expect(compareCloudflareVersions("1.1.6-cf.1", "1.1.5-cf.9")).toBe(1);
    expect(compareCloudflareVersions("1.1.5", "1.1.5-cf.1")).toBe(-1);
  });
});
