/**
 * Centralized API configuration.
 * Reads from environment variables with safe defaults.
 */

import { getTenantSlugFromHost } from "./tenant-domain";

export const API_BASE_URL =
  process.env.NEXT_PUBLIC_API_URL ||
  "";

export const DEFAULT_TENANT_ID =
  process.env.NEXT_PUBLIC_TENANT_ID ||
  "00000000-0000-0000-0000-000000000001";

/**
 * Extract tenant slug from the console subdomain.
 * Pattern: <slug>.<CONSOLE_BASE_DOMAIN> → slug (see lib/tenant-domain.ts)
 * - default.console.ggid.dev → "default"
 * - acme.console.ggid.dev → "acme"
 * - console.ggid.dev (apex) → "" (use default)
 * - localhost → "" (development)
 */
export function getTenantSlugFromSubdomain(): string {
  if (typeof window === "undefined") return "";
  return getTenantSlugFromHost(window.location.hostname) ?? "";
}

/**
 * Get the effective tenant slug.
 * Priority: URL ?tenant= param > subdomain (lib/tenant-domain.ts) > "default" (for non-subdomain access)
 */
export function getEffectiveTenantSlug(): string {
  if (typeof window === "undefined") return "default";
  // URL param override
  const params = new URLSearchParams(window.location.search);
  const urlTenant = params.get("tenant");
  if (urlTenant) return urlTenant;
  
  // Subdomain
  const subdomain = getTenantSlugFromSubdomain();
  if (subdomain) return subdomain;
  
  // No subdomain → default tenant
  return "default";
}

/**
 * Resolve tenant slug to UUID via API.
 * Returns null if slug not found or API unavailable.
 */
let cachedTenantResolve: { slug: string; id: string; ts: number } | null = null;

export async function resolveTenantSlug(slug: string): Promise<string | null> {
  if (!slug) return null;
  // Don't skip "default" — resolve it to get the actual UUID

  // Cache for 5 minutes
  if (cachedTenantResolve && cachedTenantResolve.slug === slug && Date.now() - cachedTenantResolve.ts < 300000) {
    return cachedTenantResolve.id;
  }
  
  try {
    const resp = await fetch(`${API_BASE_URL}/api/v1/tenants/resolve?slug=${encodeURIComponent(slug)}`, {
      headers: { "Content-Type": "application/json" },
    });
    if (!resp.ok) return null;
    const data = await resp.json();
    const id = data.id || data.tenant_id || data.tenantId;
    if (id) {
      cachedTenantResolve = { slug, id, ts: Date.now() };
      return id;
    }
    return null;
  } catch {
    return null;
  }
}

export function buildUrl(path: string): string {
  if (path.startsWith("http")) return path;
  return `${API_BASE_URL}${path}`;
}

/**
 * Health check hook — polls API healthz endpoint.
 */
export interface HealthResult {
  online: boolean;
  latencyMs: number | null;
}

export async function checkApiHealth(): Promise<boolean> {
  const result = await checkApiHealthDetailed();
  return result.online;
}

export async function checkApiHealthDetailed(): Promise<HealthResult> {
  try {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 5000);
    const start = performance.now();
    const resp = await fetch(`${API_BASE_URL}/healthz`, {
      signal: controller.signal,
      headers: { "X-Tenant-ID": DEFAULT_TENANT_ID },
    });
    clearTimeout(timeout);
    const latencyMs = Math.round(performance.now() - start);
    return { online: resp.ok, latencyMs };
  } catch {
    return { online: false, latencyMs: null };
  }
}
