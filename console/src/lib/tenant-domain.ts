/**
 * Single source of truth for the console's tenant-subdomain domain.
 *
 * Production: console.ggid.dev  →  <slug>.console.ggid.dev
 *
 * Override priority:
 *   1. NEXT_PUBLIC_CONSOLE_BASE_DOMAIN - baked into the bundle at build time
 *      (see console/Dockerfile ARG of the same name). Applies to both the
 *      client bundle and the server/middleware.
 *   2. CONSOLE_BASE_DOMAIN - runtime env, read by the Next.js server
 *      (middleware / route handlers) when no build-time value was set.
 *   3. "console.ggid.dev" - the public production default.
 *
 * Dev hosts without a subdomain (localhost / IP / bare apex) resolve to
 * the default tenant.
 */

export const CONSOLE_BASE_DOMAIN: string = (
  process.env.NEXT_PUBLIC_CONSOLE_BASE_DOMAIN ||
  process.env.CONSOLE_BASE_DOMAIN ||
  "console.ggid.dev"
).trim().toLowerCase();

/**
 * Extract the tenant slug from a Host header / hostname.
 * Pattern: <slug>.console.ggid.dev → "slug"
 *  - default.console.ggid.dev → "default"
 *  - acme.console.ggid.dev     → "acme"
 *  - console.ggid.dev (apex)   → null (use default tenant)
 *  - localhost / IP            → null (development)
 *  - www.<domain>              → null
 */
export function getTenantSlugFromHost(host: string | null | undefined): string | null {
  if (!host) return null;
  // Strip an optional port (dev servers: acme.localhost:3000)
  const hostname = host.split(":")[0].toLowerCase();

  if (hostname === "localhost" || hostname.endsWith(".localhost") || /^\d+\.\d+\.\d+\.\d+$/.test(hostname)) {
    return null;
  }

  const suffix = "." + CONSOLE_BASE_DOMAIN;
  if (!hostname.endsWith(suffix)) return null;

  const slug = hostname.slice(0, -suffix.length);
  if (!slug || slug === "www" || slug.includes(".")) return null;
  return slug;
}

/** Full console host for a tenant slug (no scheme). */
export function getTenantHost(slug: string): string {
  return `${slug}.${CONSOLE_BASE_DOMAIN}`;
}

/** Absolute console URL for a tenant slug. */
export function getTenantUrl(slug: string): string {
  return `https://${getTenantHost(slug)}`;
}
