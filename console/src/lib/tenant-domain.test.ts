import { afterEach, describe, expect, it, vi } from "vitest";

/**
 * These tests exercise the *default* (no env override) behaviour by reading the
 * compiled module fresh for each case. The env-driven variants re-import the
 * module after mutating process.env.
 */
async function loadFresh() {
  vi.resetModules();
  return await import("./tenant-domain");
}

describe("tenant-domain: base domain", () => {
  const saved = { ...process.env };

  afterEach(() => {
    process.env = { ...saved };
  });

  it("defaults the console base domain to the public production domain", async () => {
    delete process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN;
    delete process.env.CONSOLE_BASE_DOMAIN;
    const mod = await loadFresh();
    expect(mod.CONSOLE_BASE_DOMAIN).toBe("console.ggid.dev");
  });

  it("prefers NEXT_PUBLIC_CONSOLE_BASE_DOMAIN when set", async () => {
    process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN = "Console.Example.Com ";
    const mod = await loadFresh();
    expect(mod.CONSOLE_BASE_DOMAIN).toBe("console.example.com");
  });

  it("falls back to CONSOLE_BASE_DOMAIN when the public var is absent", async () => {
    delete process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN;
    process.env.CONSOLE_BASE_DOMAIN = "console.staging.internal";
    const mod = await loadFresh();
    expect(mod.CONSOLE_BASE_DOMAIN).toBe("console.staging.internal");
  });
});

describe("tenant-domain: getTenantSlugFromHost (default domain)", () => {
  it("extracts the slug from <slug>.console.ggid.dev", async () => {
    delete process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN;
    delete process.env.CONSOLE_BASE_DOMAIN;
    const mod = await loadFresh();
    expect(mod.getTenantSlugFromHost("acme.console.ggid.dev")).toBe("acme");
    expect(mod.getTenantSlugFromHost("default.console.ggid.dev")).toBe("default");
    expect(mod.getTenantSlugFromHost("ACME.console.ggid.dev")).toBe("acme");
  });

  it("strips a port", async () => {
    const mod = await loadFresh();
    expect(mod.getTenantSlugFromHost("acme.console.ggid.dev:3000")).toBe("acme");
  });

  it("returns null for the apex, www, dev hosts and foreign/legacy domains", async () => {
    const mod = await loadFresh();
    expect(mod.getTenantSlugFromHost("console.ggid.dev")).toBeNull();
    expect(mod.getTenantSlugFromHost("www.console.ggid.dev")).toBeNull();
    expect(mod.getTenantSlugFromHost("localhost")).toBeNull();
    expect(mod.getTenantSlugFromHost("127.0.0.1")).toBeNull();
    // Legacy / unrelated hosts must NOT be parsed as tenant slugs.
    expect(mod.getTenantSlugFromHost("acme.ggid-console.iot2.win")).toBeNull();
    expect(mod.getTenantSlugFromHost("evil.example.org")).toBeNull();
    // Multi-label prefix is not a slug.
    expect(mod.getTenantSlugFromHost("a.b.console.ggid.dev")).toBeNull();
    expect(mod.getTenantSlugFromHost(null)).toBeNull();
  });
});

describe("tenant-domain: getTenantHost / getTenantUrl", () => {
  it("builds host and url on the base domain", async () => {
    delete process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN;
    delete process.env.CONSOLE_BASE_DOMAIN;
    const mod = await loadFresh();
    expect(mod.getTenantHost("acme")).toBe("acme.console.ggid.dev");
    expect(mod.getTenantUrl("acme")).toBe("https://acme.console.ggid.dev");
  });

  it("round-trips slug -> host -> slug", async () => {
    const mod = await loadFresh();
    expect(mod.getTenantSlugFromHost(mod.getTenantHost("acme"))).toBe("acme");
  });
});
