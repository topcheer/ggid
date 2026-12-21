/**
 * `useGGIDAuth(client)` - React bindings for `GGIDClient` (React hooks only,
 * no React Native imports, so it works with react-native-renderer as well).
 *
 *   // One client per app is the recommendation: a module-level instance, or one
 *   // memoised for the component tree that signs people in.
 *   const ggid = useMemo(() => new GGIDClient({ clientId, redirectUri }), []);
 *   const auth = useGGIDAuth(ggid);
 *   auth.signIn();            // hosted sign-in
 *   auth.signInWithApple();
 *   auth.signInWithPassword({ username, password });   // no browser in authorizeRedirect: 'api'
 *   auth.verifyMFA(error.mfaChallenge, '123456');
 *   auth.signInWith(connector);
 *   auth.signOut();
 */

import { useCallback, useEffect, useRef, useState } from 'react';
import { GGIDClient } from './client';
import { GGIDError, isGGIDError } from './errors';
import { GGIDMFAChallenge, GGIDPasswordCredentials, GGIDSocialConnector, GGIDSession } from './types';

export interface GGIDAuthState {
  /** The stored session (restored on mount, replaced by every sign-in / refresh). */
  session: GGIDSession | null;
  /** True while the initial restore or a sign-in is in flight. */
  loading: boolean;
  /** The last error a sign-in threw (cancelled sign-ins resolve `null` instead). */
  error: GGIDError | null;
  isAuthenticated: boolean;
}

export interface GGIDAuthActions {
  /** Hosted sign-in. `null` when the person dismissed the browser. */
  signIn(): Promise<GGIDSession | null>;
  /** Sign in with a connector listed by `client.socialConnectors()`. */
  signInWith(connector: GGIDSocialConnector): Promise<GGIDSession | null>;
  /** Sign in with Apple (native sheet, browser fallback). */
  signInWithApple(): Promise<GGIDSession | null>;
  /** Sign in with a username (or e-mail) and a password - no browser in `authorizeRedirect: 'api'`. `mfa_required` / `consent_required` land in `error` with their request, as everywhere else. */
  signInWithPassword(credentials: GGIDPasswordCredentials, mfaCode?: string): Promise<GGIDSession>;
  /** Complete a password sign-in that answered `mfa_required`: the challenge the error carried, and the code. */
  verifyMFA(challenge: GGIDMFAChallenge, code: string): Promise<GGIDSession>;
  /** Force a refresh and adopt the new session. */
  refresh(): Promise<GGIDSession>;
  /** Revoke the tokens and drop the session. Never throws. */
  signOut(): Promise<void>;
}

export type GGIDAuth = GGIDAuthState & GGIDAuthActions;

function toGGIDError(error: unknown): GGIDError {
  if (isGGIDError(error)) return error;
  return new GGIDError('network_error', error instanceof Error ? error.message : String(error), { cause: error });
}

export function useGGIDAuth(client: GGIDClient): GGIDAuth {
  const [session, setSession] = useState<GGIDSession | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<GGIDError | null>(null);
  // The latest client, for callbacks that outlive a render.
  const clientRef = useRef(client);
  clientRef.current = client;

  useEffect(() => {
    let active = true;
    setLoading(true);
    client
      .restore()
      .then((restored) => {
        if (!active) return;
        setSession(restored);
        setError(null);
      })
      .catch((cause: unknown) => {
        if (!active) return;
        setSession(null);
        setError(toGGIDError(cause));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [client]);

  const run = useCallback(async <T extends GGIDSession | null>(work: (ggid: GGIDClient) => Promise<T>): Promise<T> => {
    setLoading(true);
    setError(null);
    try {
      const next = await work(clientRef.current);
      setSession(next);
      return next;
    } catch (cause) {
      setError(toGGIDError(cause));
      throw cause;
    } finally {
      setLoading(false);
    }
  }, []);

  const signIn = useCallback(() => run((ggid) => ggid.hostedSignIn()), [run]);
  const signInWith = useCallback((connector: GGIDSocialConnector) => run((ggid) => ggid.signInWithConnector(connector)), [run]);
  const signInWithApple = useCallback(() => run((ggid) => ggid.signInWithApple()), [run]);
  const signInWithPassword = useCallback((credentials: GGIDPasswordCredentials, mfaCode?: string) => run((ggid) => ggid.signInWithPassword(credentials, mfaCode)), [run]);
  const verifyMFA = useCallback((challenge: GGIDMFAChallenge, code: string) => run((ggid) => ggid.verifyMFA(challenge, code)), [run]);

  const refresh = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const next = await clientRef.current.refresh();
      setSession(next);
      return next;
    } catch (cause) {
      if (isGGIDError(cause) && cause.code === 'session_expired') setSession(null);
      setError(toGGIDError(cause));
      throw cause;
    } finally {
      setLoading(false);
    }
  }, []);

  const signOut = useCallback(async () => {
    setLoading(true);
    try {
      await clientRef.current.signOut();
      setSession(null);
      setError(null);
    } finally {
      setLoading(false);
    }
  }, []);

  return { session, loading, error, isAuthenticated: session !== null, signIn, signInWith, signInWithApple, signInWithPassword, verifyMFA, refresh, signOut };
}
