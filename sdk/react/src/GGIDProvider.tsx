/**
 * GGID React SDK — Provider Component
 *
 * Usage:
 *   <GGIDProvider config={{ apiBaseUrl: 'https://api.ggid.dev', tenantId: '...' }}>
 *     <App />
 *   </GGIDProvider>
 */

import { createContext, useState, useEffect, useCallback, useRef, type ReactNode } from 'react';
import type { GGIDConfig, GGIDUser, GGIDTokenSet, GGIDAuthState, GGIDAuthContextValue } from './types';
import { generateOAuthState, validateOAuthState } from './oauthState';

// --- Context ---

export const GGIDAuthContext = createContext<GGIDAuthContextValue | null>(null);

// --- Storage helpers ---

function loadTokenSet(storageKey: string): GGIDTokenSet | null {
  try {
    const raw = localStorage.getItem(storageKey);
    return raw ? JSON.parse(raw) : null;
  } catch {
    return null;
  }
}

function saveTokenSet(storageKey: string, ts: GGIDTokenSet | null) {
  if (ts) {
    localStorage.setItem(storageKey, JSON.stringify(ts));
  } else {
    localStorage.removeItem(storageKey);
  }
}

// --- Provider ---

export function GGIDProvider({
  config,
  children,
}: {
  config: GGIDConfig;
  children: ReactNode;
}) {
  const storageKey = config.storageKey || 'ggid_token';

  const [state, setState] = useState<GGIDAuthState>(() => {
    const tokenSet = typeof window !== 'undefined' ? loadTokenSet(storageKey) : null;
    return {
      user: null,
      tokenSet,
      isLoading: !!tokenSet,
      isAuthenticated: !!tokenSet,
      error: null,
    };
  });

  // Load user profile on mount if token exists
  useEffect(() => {
    if (!state.tokenSet) return;
    const token = state.tokenSet.access_token;
    fetch(`${config.apiBaseUrl}/api/v1/users/me`, {
      headers: {
        Authorization: `Bearer ${token}`,
        'X-Tenant-ID': config.tenantId,
      },
    })
      .then(async (r) => {
        if (!r.ok) throw new Error('Failed to load user');
        const user = await r.json();
        setState((prev) => ({ ...prev, user, isLoading: false }));
      })
      .catch(() => {
        // Token expired or invalid — clear and reset
        saveTokenSet(storageKey, null);
        setState({ user: null, tokenSet: null, isLoading: false, isAuthenticated: false, error: null });
      });
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  // --- Token auto-refresh (60s before expiry) ---
  const refreshTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const refreshPromiseRef = useRef<Promise<GGIDTokenSet | null> | null>(null);

  const refreshToken = useCallback(async (): Promise<GGIDTokenSet | null> => {
    // Dedup concurrent refresh calls to prevent race conditions with token rotation.
    if (refreshPromiseRef.current) return refreshPromiseRef.current;

    const current = loadTokenSet(storageKey);
    if (!current?.refresh_token) return null;

    refreshPromiseRef.current = (async () => {
      try {
        const resp = await fetch(`${config.apiBaseUrl}/api/v1/oauth/token`, {
          method: 'POST',
          headers: {
            'Content-Type': 'application/x-www-form-urlencoded',
            'X-Tenant-ID': config.tenantId,
          },
          body: new URLSearchParams({
            grant_type: 'refresh_token',
            refresh_token: current.refresh_token,
          }),
        });

        if (!resp.ok) throw new Error('Token refresh failed');

        const newTokenSet: GGIDTokenSet = await resp.json();
        saveTokenSet(storageKey, newTokenSet);
        setState((prev) => ({ ...prev, tokenSet: newTokenSet }));
        return newTokenSet;
      } catch {
        // Refresh failed — logout
        saveTokenSet(storageKey, null);
        setState({ user: null, tokenSet: null, isLoading: false, isAuthenticated: false, error: 'Session expired' });
        return null;
      } finally {
        refreshPromiseRef.current = null;
      }
    })();

    return refreshPromiseRef.current;
  }, [config.apiBaseUrl, config.tenantId, storageKey]);

  useEffect(() => {
    if (!state.tokenSet?.access_token) return;
    if (refreshTimerRef.current) clearTimeout(refreshTimerRef.current);

    // Parse expiry from JWT or expires_at
    let expiresAt: number | undefined;
    if (state.tokenSet.expires_at) {
      expiresAt = state.tokenSet.expires_at > 1e12 ? state.tokenSet.expires_at : state.tokenSet.expires_at * 1000;
    } else {
      try {
        const payload = JSON.parse(atob(state.tokenSet.access_token.split('.')[1]));
        if (payload.exp) expiresAt = payload.exp * 1000;
      } catch { return; }
    }

    if (!expiresAt) return;
    const delay = Math.max(expiresAt - Date.now() - 60_000, 5_000);
    if (delay <= 0) return;

    refreshTimerRef.current = setTimeout(refreshToken, delay);
    return () => { if (refreshTimerRef.current) clearTimeout(refreshTimerRef.current); };
  }, [state.tokenSet?.access_token, state.tokenSet?.expires_at, refreshToken]);

  const login = useCallback(async (username: string, password: string) => {
    setState((prev) => ({ ...prev, isLoading: true, error: null }));
    try {
      const resp = await fetch(`${config.apiBaseUrl}/api/v1/auth/login`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'X-Tenant-ID': config.tenantId,
        },
        body: JSON.stringify({ username, password }),
      });
      if (!resp.ok) {
        const data = await resp.json().catch(() => ({}));
        throw new Error(data.error || data.message || 'Login failed');
      }
      const tokenSet: GGIDTokenSet = await resp.json();
      saveTokenSet(storageKey, tokenSet);
      setState({
        user: null, // Will be loaded by useEffect on next render cycle
        tokenSet,
        isLoading: false,
        isAuthenticated: true,
        error: null,
      });
    } catch (err) {
      setState((prev) => ({
        ...prev,
        isLoading: false,
        error: err instanceof Error ? err.message : 'Login failed',
      }));
      throw err;
    }
  }, [config.apiBaseUrl, config.tenantId, storageKey]);

  const logout = useCallback(() => {
    saveTokenSet(storageKey, null);
    setState({ user: null, tokenSet: null, isLoading: false, isAuthenticated: false, error: null });
  }, [storageKey]);

  const getAccessToken = useCallback(() => {
    return state.tokenSet?.access_token || null;
  }, [state.tokenSet]);

  const hasRole = useCallback((role: string) => {
    return state.user?.roles?.includes(role) ?? false;
  }, [state.user]);

  const hasScope = useCallback((scope: string) => {
    return state.user?.scopes?.includes(scope) ?? false;
  }, [state.user]);

  const hasPermission = useCallback((permission: string) => {
    if (!state.user?.permissions) return false;
    if (state.user.permissions.includes('admin')) return true;
    return state.user.permissions.includes(permission);
  }, [state.user]);

  // --- OAuth2 Authorization Code + PKCE ---

  const loginWithOAuth = useCallback(async () => {
    if (!config.clientId || !config.redirectUri) {
      throw new Error('clientId and redirectUri are required for OAuth2 PKCE flow');
    }

    // Generate PKCE code_verifier and code_challenge
    const verifierBytes = new Uint8Array(32);
    (globalThis.crypto ?? window.crypto).getRandomValues(verifierBytes);
    const verifier = btoa(String.fromCharCode(...verifierBytes))
      .replace(/\+/g, '-').replace(/\//g, '_').replace(/=/g, '');

    const encoder = new TextEncoder();
    const digest = await crypto.subtle.digest('SHA-256', encoder.encode(verifier));
    const challenge = btoa(String.fromCharCode(...new Uint8Array(digest)))
      .replace(/\+/g, '-').replace(/\//g, '_').replace(/=/g, '');

    // Store verifier and state for callback (state prevents login CSRF)
    const state = generateOAuthState();
    localStorage.setItem(`${storageKey}_pkce_verifier`, verifier);
    localStorage.setItem(`${storageKey}_oauth_state`, state);

    const params = new URLSearchParams({
      response_type: 'code',
      client_id: config.clientId,
      redirect_uri: config.redirectUri,
      scope: (config.scopes || ['openid', 'profile', 'email']).join(' '),
      state,
      code_challenge: challenge,
      code_challenge_method: 'S256',
    });

    const authUrl = `${config.apiBaseUrl}/api/v1/oauth/authorize?${params.toString()}`;
    window.location.href = authUrl;
  }, [config.apiBaseUrl, config.clientId, config.redirectUri, config.scopes, storageKey]);

  const handleOAuthCallback = useCallback(async (code: string, receivedState?: string): Promise<boolean> => {
    const verifier = localStorage.getItem(`${storageKey}_pkce_verifier`);
    const expectedState = localStorage.getItem(`${storageKey}_oauth_state`);
    if (!verifier) return false;

    // CSRF protection: state must match what we generated in loginWithOAuth
    if (!validateOAuthState(expectedState, receivedState)) {
      localStorage.removeItem(`${storageKey}_pkce_verifier`);
      localStorage.removeItem(`${storageKey}_oauth_state`);
      return false;
    }

    try {
      const resp = await fetch(`${config.apiBaseUrl}/api/v1/oauth/token`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/x-www-form-urlencoded',
          'X-Tenant-ID': config.tenantId,
        },
        body: new URLSearchParams({
          grant_type: 'authorization_code',
          code,
          redirect_uri: config.redirectUri!,
          client_id: config.clientId!,
          code_verifier: verifier,
        }),
      });

      if (!resp.ok) return false;

      const tokenSet: GGIDTokenSet = await resp.json();
      saveTokenSet(storageKey, tokenSet);

      // Load user profile
      const userResp = await fetch(`${config.apiBaseUrl}/api/v1/users/me`, {
        headers: {
          Authorization: `Bearer ${tokenSet.access_token}`,
          'X-Tenant-ID': config.tenantId,
        },
      });
      const user = userResp.ok ? await userResp.json() : null;

      setState({
        user,
        tokenSet,
        isLoading: false,
        isAuthenticated: true,
        error: null,
      });
      return true;
    } catch {
      return false;
    } finally {
      // Clear one-time secrets regardless of outcome
      localStorage.removeItem(`${storageKey}_pkce_verifier`);
      localStorage.removeItem(`${storageKey}_oauth_state`);
    }
  }, [config.apiBaseUrl, config.clientId, config.redirectUri, config.tenantId, storageKey]);

  const ctx: GGIDAuthContextValue = {
    ...state,
    login,
    loginWithOAuth,
    handleOAuthCallback,
    logout,
    getAccessToken,
    hasRole,
    hasScope,
    hasPermission,
  };

  return <GGIDAuthContext.Provider value={ctx}>{children}</GGIDAuthContext.Provider>;
}
