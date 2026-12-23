/**
 * Errors of the SDK. `code` carries the Swift `Code` strings
 * (`GGIDError.swift` raw values) so logs and dashboards line up across SDKs;
 * the account-choice codes below are the auth service's own `error_code` strings.
 */

import type { GGIDAccountChoice, GGIDConsentRequest, GGIDMFAChallenge } from './types';

export type GGIDErrorCode =
  | 'invalid_configuration'
  | 'invalid_client'
  | 'invalid_grant'
  | 'invalid_request'
  | 'invalid_state'
  | 'invalid_nonce'
  | 'auth_ticket_rejected'
  | 'session_expired'
  | 'consent_required'
  | 'account_choice_required'
  | 'social_sign_in_cancelled'
  | 'social_sign_in_failed'
  | 'social_sign_in_unavailable'
  | 'apple_sign_in_unavailable'
  | 'network_error'
  | 'server_error'
  | 'rate_limited'
  | 'unauthorized'
  | 'not_found'
  | 'decoding_error'
  | 'password_not_set'
  // Present in the Swift SDK's Code enum as well.
  | 'invalid_credentials'
  | 'reauthentication_required'
  | 'storage_error'
  // The auth service's `error_code` strings for the account choice
  // (`POST /api/v1/auth/social/provision`), one `GGIDError.code` each.
  | 'invalid_mfa'
  | 'account_locked'
  | 'email_taken'
  | 'email_not_verified'
  // The bind needs the account's MFA code: `error.accountChoice` is the choice to settle again;
  // a password sign-in that needs one carries `mfaChallenge` for `verifyMFA`.
  | 'mfa_required'
  // A password sign-in whose password must be changed first (`must_change_password`): `userId` names the account.
  | 'password_change_required';

export interface GGIDErrorDetails {
  status?: number;
  retryAfterSeconds?: number;
  requestId?: string;
  /** The underlying error (network / storage) or the pending request a `*_required` code refers to. */
  cause?: unknown;
  /** The pending account choice behind `account_choice_required` / `mfa_required` (same object as `cause`). */
  accountChoice?: GGIDAccountChoice;
  /** The consent behind `consent_required` (same object as `cause`). */
  consent?: GGIDConsentRequest;
  /** The MFA challenge behind a password sign-in's `mfa_required` (same object as `cause`): `verifyMFA(challenge, code)` continues it. */
  mfaChallenge?: GGIDMFAChallenge;
  /** The account a `password_change_required` error is about. */
  userId?: string;
  /** Sign-in attempts left before the account locks, when the server named it (`invalid_credentials`). */
  remainingAttempts?: number;
}

export class GGIDError extends Error {
  readonly code: GGIDErrorCode;
  readonly status?: number;
  readonly retryAfterSeconds?: number;
  readonly requestId?: string;
  readonly cause?: unknown;
  /** The pending account choice of an `account_choice_required` / `mfa_required` error. */
  readonly accountChoice?: GGIDAccountChoice;
  /** The consent a `consent_required` error asks the app to settle (`approveConsent`). */
  readonly consent?: GGIDConsentRequest;
  /** The MFA challenge a password sign-in's `mfa_required` error carries (`verifyMFA`). */
  readonly mfaChallenge?: GGIDMFAChallenge;
  /** The account a `password_change_required` error is about. */
  readonly userId?: string;
  /** Sign-in attempts left before the account locks, when the server named it (`invalid_credentials`). */
  readonly remainingAttempts?: number;

  constructor(code: GGIDErrorCode, message?: string, details: GGIDErrorDetails = {}) {
    super(message ?? defaultMessage(code));
    this.name = 'GGIDError';
    this.code = code;
    this.status = details.status;
    this.retryAfterSeconds = details.retryAfterSeconds;
    this.requestId = details.requestId;
    this.cause = details.cause;
    this.accountChoice = details.accountChoice;
    this.consent = details.consent;
    this.mfaChallenge = details.mfaChallenge;
    this.userId = details.userId;
    this.remainingAttempts = details.remainingAttempts;
    Object.setPrototypeOf(this, GGIDError.prototype);
  }

  static is(value: unknown): value is GGIDError {
    return value instanceof GGIDError;
  }

  /** A user-facing sentence (`GGIDError.errorDescription`), never a server payload. */
  get userMessage(): string {
    return defaultMessage(this.code);
  }
}

export function isGGIDError(value: unknown): value is GGIDError {
  return value instanceof GGIDError || (typeof value === 'object' && value !== null && (value as { name?: unknown }).name === 'GGIDError');
}

/** Re-wrap an unknown throw: `GGIDError` passes through, anything else becomes `network_error`. */
export function asNetworkError(error: unknown): GGIDError {
  if (isGGIDError(error)) return error;
  return new GGIDError('network_error', error instanceof Error ? error.message : String(error), { cause: error });
}

function defaultMessage(code: GGIDErrorCode): string {
  switch (code) {
    case 'invalid_configuration':
      return 'The app\'s sign-in configuration is invalid.';
    case 'invalid_client':
      return 'This app is not allowed to sign in.';
    case 'invalid_grant':
      return 'The sign-in could not be completed. Please sign in again.';
    case 'invalid_request':
      return 'The sign-in request was refused.';
    case 'invalid_state':
      return 'The sign-in response could not be verified. Please sign in again.';
    case 'invalid_nonce':
      return 'The sign-in response could not be verified. Please sign in again.';
    case 'auth_ticket_rejected':
      return 'Your sign-in ticket is no longer valid. Please sign in again.';
    case 'session_expired':
      return 'Your session has ended. Please sign in again.';
    case 'consent_required':
      return 'The account has not approved this app yet.';
    case 'account_choice_required':
      return 'Choose an account to continue.';
    case 'social_sign_in_cancelled':
      return 'Sign-in was cancelled.';
    case 'social_sign_in_failed':
      return 'The sign-in provider refused the sign-in.';
    case 'social_sign_in_unavailable':
      return 'This sign-in method is not available here.';
    case 'apple_sign_in_unavailable':
      return 'Sign in with Apple is not available on this device.';
    case 'network_error':
      return 'The sign-in service could not be reached.';
    case 'server_error':
      return 'The sign-in service had a problem. Please try again.';
    case 'rate_limited':
      return 'Too many attempts. Please wait and try again.';
    case 'unauthorized':
      return 'That request was not authorized.';
    case 'not_found':
      return 'That resource does not exist.';
    case 'decoding_error':
      return 'The sign-in service answered in an unexpected way.';
    case 'password_not_set':
      return 'This account has no password. Sign in the way it was created.';
    case 'invalid_credentials':
      return 'The credentials were not accepted.';
    case 'reauthentication_required':
      return 'Please prove it is you, then try again.';
    case 'storage_error':
      return 'The session could not be stored on this device.';
    case 'invalid_mfa':
      return 'The MFA code was not accepted.';
    case 'account_locked':
      return 'This account is locked. Try again later.';
    case 'email_taken':
      return 'An account with this email already exists. Sign in to it to link the two.';
    case 'email_not_verified':
      return 'This account has not verified its email address yet.';
    case 'mfa_required':
      return 'Enter the account\'s MFA code to continue.';
    case 'password_change_required':
      return 'Your password must be changed before you can sign in.';
    default:
      return 'Sign-in failed.';
  }
}
