/**
 * GGID React Native SDK integration layer.
 * Previously hand-rolled OAuth - now uses @ggid/react-native-sdk.
 * This file provides backward-compatible wrappers for the App component.
 */

import { GGIDClient } from '../../sdk/react-native/src/client';
import type { GGIDConfig, GGIDSession, GGIDUser, GGIDClaims } from '../../sdk/react-native/src/types';

// --- Configuration ---
export const GGID_CONFIG = {
  url: process.env.EXPO_PUBLIC_GGID_URL || 'https://ggid.iot2.win',
  clientId: process.env.EXPO_PUBLIC_CLIENT_ID || 'gcid__sbYZX3_2aJ4eDz-Oy1qRQ',
  redirectUri: process.env.EXPO_PUBLIC_REDIRECT_URI || 'exp://localhost:8081/+redirect',
  tenantId: process.env.EXPO_PUBLIC_TENANT_ID || '00000000-0000-0000-0000-000000000001',
  scopes: 'openid profile email',
};

// --- Lazy singleton client ---
let _client: GGIDClient | null = null;

function getClient(): GGIDClient {
  if (!_client) {
    _client = new GGIDClient({
      baseUrl: GGID_CONFIG.url,
      tenantId: GGID_CONFIG.tenantId,
      clientId: GGID_CONFIG.clientId,
      redirectUri: GGID_CONFIG.redirectUri,
      scopes: GGID_CONFIG.scopes,
    });
  }
  return _client;
}

// --- Backward-compatible types for App.tsx ---
export interface UserInfo {
  sub: string;
  email?: string;
  email_verified?: boolean;
  name?: string;
  preferred_username?: string;
  picture?: string;
  tenant_id?: string;
  roles?: string[];
}

export interface JWTCclaims {
  sub?: string;
  iss?: string;
  aud?: string;
  exp?: number;
  iat?: number;
  email?: string;
  scope?: string;
  permissions?: string[];
  tenant_id?: string;
  roles?: string[];
  [key: string]: any;
}

export interface TokenResponse {
  access_token: string;
  token_type: string;
  expires_in: number;
  refresh_token?: string;
  id_token?: string;
  scope?: string;
}

// --- Map SDK GGIDUser to legacy UserInfo ---
function toUserInfo(user: GGIDUser | null): UserInfo | null {
  if (!user) return null;
  return {
    sub: user.sub,
    name: user.name,
    email: user.email,
    preferred_username: user.name,
    picture: user.picture,
    roles: user.roles,
  };
}

// --- Public API (same signatures as before, backed by SDK) ---

export async function login(): Promise<{ token: TokenResponse; userInfo: UserInfo }> {
  const client = getClient();
  const session = await client.login();
  if (!session) throw new Error('Login cancelled or failed');

  const userInfo = toUserInfo(session.user);
  if (!userInfo) throw new Error('Failed to get user info');

  return {
    token: {
      access_token: session.accessToken,
      token_type: 'Bearer',
      expires_in: Math.floor((session.expiresAt - Date.now()) / 1000),
      refresh_token: session.refreshToken,
    },
    userInfo,
  };
}

export async function logout(): Promise<void> {
  await getClient().logout();
}

export async function getStoredToken(): Promise<string | null> {
  const session = await getClient().getSession();
  return session?.accessToken || null;
}

export async function getStoredUserInfo(): Promise<UserInfo | null> {
  const session = await getClient().getSession();
  return toUserInfo(session?.user ?? null);
}

export async function clearSession(): Promise<void> {
  await getClient().logout();
}

export function parseJWT(token: string): JWTCclaims {
  const claims = getClient().decodeClaims(token);
  if (!claims) return {};
  return {
    sub: claims.sub,
    iss: claims.iss,
    exp: claims.exp,
    iat: claims.iat,
    scope: claims.scope,
    permissions: claims.permissions,
    tenant_id: claims.tenant_id,
    roles: claims.roles,
  };
}
