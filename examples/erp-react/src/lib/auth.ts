/**
 * Cross-Board ERP Demo - React/Next.js Frontend
 * Auth is now handled by @ggid/sdk-react (GGIDProvider + useGGIDAuth).
 * This file provides API helpers that use the SDK's token for backend calls.
 */

export const API_BASE = process.env.NEXT_PUBLIC_API_BASE || 'http://localhost:3200';
const TENANT = process.env.NEXT_PUBLIC_TENANT_ID || '00000000-0000-0000-0000-000000000003';

/**
 * Get stored access token (managed by SDK GGIDProvider).
 * Kept for backward compat with pages that make direct API calls.
 */
export function getToken(): string | null {
  if (typeof window === 'undefined') return null;
  try {
    const raw = localStorage.getItem('ggid_token');
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    return parsed.access_token || null;
  } catch {
    return null;
  }
}

/** Build auth headers for API calls to the Node backend */
export function authHeader(): Record<string, string> {
  const t = getToken();
  const h: Record<string, string> = { 'X-Tenant-ID': TENANT };
  if (t) h['Authorization'] = `Bearer ${t}`;
  return h;
}
