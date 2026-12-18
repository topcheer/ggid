package service

import (
	"context"
	"crypto/rsa"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
)

// suppress unused import warnings — crypto is used in SocialLogin path.
var _ = crypto.HashPassword

// maxSessionsPerUser caps the number of concurrent active sessions per user.
// Oldest sessions beyond this limit are revoked on new login.
const maxSessionsPerUser = 10

// AuthService orchestrates the authentication workflow:
// login, logout, register, refresh, password flows, session management, MFA.
type AuthService struct {
	cfg *conf.Config
	// (R486 sa-63 NEW-1) serializes runtime password-policy writes and
	// guards the cfg mirror fallback reads; the hot read path goes through
	// passwordService.GetPolicy (own RWMutex) instead of cfg.Password.
	policyMu        sync.RWMutex
	chain           *authprovider.Chain
	credentialRepo  CredentialRepo
	tokenService    *TokenService
	sessionService  *SessionService
	passwordService *PasswordService
	rateLimiter     *RateLimiter
	identityClient  IdentityClient
	mfaService      *MFAService
	backupCodeSvc   *BackupCodeService
	emailService    *EmailService
	emailSender     PasswordResetEmailSender
	// (#19) JTI blocklist for immediate access-token invalidation on logout.
	// Wired via SetJTIBlocklist (created later in cmd/main.go than this service).
	jtiBlocklist *ggidauth.JTIBlocklist
	// (#27) Optional pool for cross-store revocation: /auth/logout must also
	// revoke oauth-native refresh tokens (oidc_refresh_tokens) when presented.
	// Mirrors the reverse direction in oauth RevokeToken (token_revocation.go).
	revocationPool RevocationPool
}

// RevocationPool (#27/#30) is the executor surface Logout needs for the
// oauth-native mirror UPDATE (+ #30 RETURNING capture). *pgxpool.Pool
// satisfies it in production.
type RevocationPool interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PasswordResetEmailSender sends password reset emails.
type PasswordResetEmailSender interface {
	Send(ctx context.Context, to, subject, body string) error
}

// NewAuthService creates a new AuthService with all dependencies.
func NewAuthService(
	cfg *conf.Config,
	chain *authprovider.Chain,
	credRepo CredentialRepo,
	tokenSvc *TokenService,
	sessionSvc *SessionService,
	passwordSvc *PasswordService,
	rateLimiter *RateLimiter,
	identityClient IdentityClient,
	mfaSvc *MFAService,
) *AuthService {
	return &AuthService{
		cfg:             cfg,
		chain:           chain,
		credentialRepo:  credRepo,
		tokenService:    tokenSvc,
		sessionService:  sessionSvc,
		passwordService: passwordSvc,
		rateLimiter:     rateLimiter,
		identityClient:  identityClient,
		mfaService:      mfaSvc,
		emailService:    NewEmailService(rateLimiter.rdb),
	}
}

// SetBackupCodeService injects the backup code service for MFA backup code generation/verification.
func (s *AuthService) SetBackupCodeService(bcs *BackupCodeService) {
	s.backupCodeSvc = bcs
}

// BackupCodeService returns the backup code service (may be nil if not configured).
func (s *AuthService) BackupCodeService() *BackupCodeService {
	return s.backupCodeSvc
}

// GetPasswordPolicy returns the current password policy configuration.
// PublicKey returns the RSA public key for JWT verification.
func (s *AuthService) PublicKey() *rsa.PublicKey {
	return s.tokenService.PublicKey()
}

func (s *AuthService) GetPasswordPolicy() conf.PasswordPolicy {
	if s.passwordService == nil {
		return conf.PasswordPolicy{}
	}
	return s.passwordService.GetPolicy()
}

// SetPasswordPolicy updates the password policy at runtime.
func (s *AuthService) SetPasswordPolicy(policy conf.PasswordPolicy) {
	// (R486 sa-63 NEW-1) serialize writers: concurrent admin PUTs used to
	// interleave the cfg mirror and the passwordService copy in opposite
	// orders (SetPasswordPolicy: cfg→ps; UpdatePasswordPolicy: ps→cfg),
	// leaving the two copies permanently forked and losing RMW updates.
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	s.setPasswordPolicyLocked(policy)
}

// setPasswordPolicyLocked applies the policy to the in-memory source
// (passwordService) and the cfg mirror. Callers hold policyMu.
func (s *AuthService) setPasswordPolicyLocked(policy conf.PasswordPolicy) {
	if s.passwordService != nil {
		s.passwordService.UpdatePolicy(policy)
	}
	if s.cfg != nil {
		s.cfg.Password = policy
	}
}

// policySnapshot returns the current policy from the single in-memory
// source (passwordService), falling back to cfg when the service is
// absent. (R486 sa-63 NEW-1) direct cfg.Password reads on the login hot
// path raced admin writes.
func (s *AuthService) policySnapshot() conf.PasswordPolicy {
	if s.passwordService != nil {
		return s.passwordService.GetPolicy()
	}
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	if s.cfg == nil {
		return conf.PasswordPolicy{}
	}
	return s.cfg.Password
}

// Login authenticates a user and returns a token set.
func (s *AuthService) VerifyCredentials(ctx context.Context, username, password, ip string) (userID uuid.UUID, mfaRequired bool, err error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("tenant context required: %w", err)
	}

	// Rate limit.
	rlKey := fmt.Sprintf("login:%s", ip)
	if err := s.rateLimiter.CheckAndIncrement(ctx, rlKey, s.cfg.RateLimit.LoginPerMinute); err != nil {
		return uuid.Nil, false, err
	}

	// Authenticate via provider chain.
	authCtx := authprovider.WithTenantContext(ctx, tc.TenantID)
	result, err := s.chain.Authenticate(authCtx, authprovider.Credentials{
		Username: username,
		Password: password,
	})
	if err != nil {
		return uuid.Nil, false, ErrInvalidCredentials
	}

	// Resolve user ID.
	if result.LinkedUser == nil {
		email, _ := result.Attributes["email"].(string)
		if email == "" {
			email = username + "@ldap.local"
		}
		name, _ := result.Attributes["displayName"].(string)
		if name == "" {
			name = username
		}
		newUser, err := s.identityClient.CreateUserFromSocial(ctx, tc.TenantID, username, email, name, string(result.Provider), result.ExternalID, result.Attributes)
		if err != nil {
			return uuid.Nil, false, fmt.Errorf("auto-provision failed: %w", err)
		}
		uid := newUser.ID
		result.LinkedUser = &uid
	}
	userID = *result.LinkedUser

	userInfo, err := s.signInableAccount(ctx, tc.TenantID, userID)
	if err != nil {
		return uuid.Nil, false, err
	}

	// SECURITY: Enforce email verification for local password logins when enabled.
	// Social/LDAP providers verify emails externally, so this check only applies
	// to users who authenticated via the local credential provider.
	if s.cfg.RequireEmailVerification && result.Provider == authprovider.ProviderLocal &&
		userInfo != nil && !userInfo.EmailVerified {
		return uuid.Nil, false, fmt.Errorf("%w, please verify your email before logging in", ErrEmailVerificationRequired)
	}

	// SECURITY: Check password expiration policy (MaxAgeDays).
	// If expired, return userID with MustChangePassword flag in the response.
	if s.passwordService != nil && s.passwordService.MustChangePassword(ctx, tc.TenantID, userID) {
		return userID, false, ErrPasswordExpired
	}

	// Check MFA.
	if s.mfaService != nil && s.mfaService.HasMFAEnabled(ctx, tc.TenantID, userID) {
		return userID, true, nil
	}

	return userID, false, nil
}

// AccountMaySignIn reports whether an account may sign in right now: only an
// active account may. The passkey login asks this of the account whose passkey
// proved itself - a passkey lives in its own table and outlives the account
// it was made for, so a deleted account that still had one signed in again.
// It is the password login's rule, so the two ways in cannot disagree.
func (s *AuthService) AccountMaySignIn(ctx context.Context, tenantID, userID uuid.UUID) error {
	_, err := s.signInableAccount(ctx, tenantID, userID)
	return err
}

// signInableAccount is the rule behind every sign-in and returns the account
// it admitted. It fails closed: an account whose status cannot be read is
// refused, never admitted.
func (s *AuthService) signInableAccount(ctx context.Context, tenantID, userID uuid.UUID) (*UserInfo, error) {
	// SECURITY: Check user status — locked/disabled/deleted users must not log in.
	// The credential provider's IsLocked check only covers brute-force lockout (Redis),
	// not admin-initiated status changes in the identity service.
	userInfo, err := s.identityClient.GetUserByID(ctx, tenantID, userID)
	if err != nil {
		// SECURITY: Fail closed — if identity service is unavailable, deny login
		// rather than allowing locked/disabled/deleted users to authenticate.
		slog.Error("identity service unavailable during login, denying for security", "user_id", userID, "error", err)
		return nil, fmt.Errorf("unable to verify account status, please try again")
	}
	if userInfo != nil && userInfo.Status != "active" {
		return nil, fmt.Errorf("account is %s", userInfo.Status)
	}
	return userInfo, nil
}

// SetRevocationPool wires the optional cross-store revocation pool (#27).
// Called from cmd/main.go after the pgxpool is built; nil keeps Logout
// auth-store-only (previous behavior).
func (s *AuthService) SetRevocationPool(p RevocationPool) { s.revocationPool = p }

// SetJTIBlocklist wires the Redis-backed JTI blocklist (#19). Called from
// cmd/main.go after the blocklist is constructed; without it logout only
// revokes the refresh token + session row and live access tokens survive.
func (s *AuthService) SetJTIBlocklist(b *ggidauth.JTIBlocklist) { s.jtiBlocklist = b }

// Logout revokes the session and all associated refresh tokens.
func (s *AuthService) Logout(ctx context.Context, refreshToken string) error {
	// SECURITY: Look up session ID BEFORE revoking (revoke deletes the record).
	tokenHash := hashToken(refreshToken)
	var sessionID uuid.UUID
	var wmTenantID, wmUserID uuid.UUID // (#957 R58) for the degraded-tracking watermark fallback below
	if rt, err := s.tokenService.FindRefreshTokenByHash(ctx, tokenHash); err == nil && rt != nil {
		sessionID = rt.SessionID
		wmTenantID, wmUserID = rt.TenantID, rt.UserID
	}
	// (#27/#30) Cross-store mirror: the presented token may be oauth-native
	// (oidc_refresh_tokens, same sha256 scheme) - the auth-store lookup above
	// missed it. Mirror the oauth side's reverse UPDATE (token_revocation.go:52-58)
	// and CAPTURE session_id via RETURNING (#30): without it the #19 JTI
	// blocklist never fires for password-grant tokens (live access token
	// survives logout until natural exp - the exact gap #19 closed).
	// Runs BEFORE the auth-store revoke (R10 lesson: oauth-native tokens make
	// RevokeRefreshToken return early) and BEFORE the JTI capture chain so the
	// captured sessionID feeds FindByID. Sessions is a shared table since #24,
	// so cross-store FindByID works; the row is only revoked, never deleted.
	// oidc_refresh_tokens is not RLS-listed (036/047) so the raw exec by the
	// high-entropy hash is safe.
	if s.revocationPool != nil {
		var oauthSessionID uuid.UUID
		err := s.revocationPool.QueryRow(ctx,
			`UPDATE oidc_refresh_tokens SET revoked = true, used = true WHERE token_hash = $1 AND revoked = false RETURNING COALESCE(session_id, '00000000-0000-0000-0000-000000000000')`,
			tokenHash).Scan(&oauthSessionID)
		switch {
		case err == nil && sessionID == uuid.Nil:
			sessionID = oauthSessionID
		case err != nil && !stderrors.Is(err, pgx.ErrNoRows):
			slog.Warn("logout: failed to revoke oauth-native refresh token", "error", err) // (#26 telemetry rule)
		}
	}
	// (#19) Capture the session's live access-token JTI before revocation
	// so it can be blocklisted - otherwise the access token stays valid at
	// the gateway until natural exp even after logout.
	var liveJTI string
	var liveExp time.Time
	if sessionID != uuid.Nil && s.sessionService != nil {
		if sess, err := s.sessionService.FindByID(ctx, sessionID); err == nil && sess != nil {
			liveJTI = sess.JTI
			liveExp = sess.TokenExp
			// HIGH-4: oauth-native sessions (password grant) are invisible to the
			// auth-store RT lookup above, so wmUserID stayed Nil and the #957 R58
			// watermark fallback below never fired for them. The session row
			// carries the identity - seed the fallback from it for every flow.
			if wmUserID == uuid.Nil {
				wmTenantID, wmUserID = sess.TenantID, sess.UserID
			}
		} else if err != nil {
			// (#26) Silent fail-open made the whole #19 blocklist no-op on
			// transient DB errors with zero observability. Sibling precedent:
			// session_revocation_manager.go slog.Warn on the same class.
			slog.Warn("logout: session lookup failed - access-token JTI will NOT be blocklisted", "session_id", sessionID, "error", err)
		}
	}
	// Revoke the refresh token.
	if err := s.tokenService.RevokeRefreshToken(ctx, refreshToken); err != nil {
		return err
	}
	// Also revoke the server-side session to fully invalidate the login.
	if sessionID != uuid.Nil && s.sessionService != nil {
		if err := s.sessionService.Revoke(ctx, sessionID); err != nil {
			slog.Warn("logout: session revoke failed - session row survives logout", "session_id", sessionID, "error", err) // (#180 R71) the one #26 sibling line that was missed
		}
		// Pentest 2026-12-01 (S2-2): liveJTI is only the token presented here; the
		// session may have minted others (every refresh rotates the jti). Sweep
		// the per-session registry so those die with the session too.
		s.blocklistSessionJTIs(ctx, sessionID.String())
	}
	// (#19) Best-effort JTI blocklist write: gateway CAECheck rejects the
	// access token immediately instead of honoring it until exp.
	if s.jtiBlocklist != nil && liveJTI != "" && liveExp.After(time.Now()) {
		if err := s.jtiBlocklist.Revoke(ctx, liveJTI, liveExp); err != nil {
			slog.Warn("logout: JTI blocklist write failed - access token survives until exp", "error", err) // (#26)
		}
	}
	// (#957 R58) Degraded-tracking fallback: sessions whose INSERT failed at
	// login (grant_password.go fail-open per #21) never persisted a jti, so
	// the blocklist above cannot fire and the whole token family was immune
	// to logout for its lifetime. Fail-closed direction: when no live JTI
	// could be captured but the caller is known, write a per-user
	// revoked-before watermark (same mechanism as RevokeUser #120 R50 /
	// LogoutAll). Over-revocation of the user's other unexpired access
	// tokens is accepted: they re-authenticate; under-revocation is not.
	if s.jtiBlocklist != nil && liveJTI == "" && wmUserID != uuid.Nil {
		wmTTL := 24 * time.Hour
		if err := s.jtiBlocklist.SetRevokedBefore(ctx, wmTenantID.String(), wmUserID.String(), time.Now().UTC(), wmTTL); err != nil {
			slog.Warn("logout: degraded-tracking watermark fallback failed - access token survives until exp", "error", err)
		}
	}
	return nil
}

// LogoutByJTI revokes the session that owns a presented access token (identified
// by its jti) together with the whole refresh-token family, and blocklists the jti
// so the gateway CAE check rejects the access token immediately.
//
// (#175 R71) Bearer-token logout. The legacy /auth/logout body carried only a
// session_id; with the id a caller could revoke ANY session (no ownership
// check), and without it nothing was revoked at all. Identity here comes from the
// VERIFIED JWT only (r215/r245/r246 convention): userID/tenantID are taken from
// the token claims, and the session is revoked only if it is owned by that
// (tenant, user) pair. A token whose session cannot be found (degraded-tracking
// path #957) still gets its jti blocklisted, so the access token dies at the
// gateway even when no session row exists.
func (s *AuthService) LogoutByJTI(ctx context.Context, jti string, claimsUserID, claimsTenantID uuid.UUID, exp time.Time) error {
	jti = strings.TrimSpace(jti)
	if jti == "" {
		return fmt.Errorf("jti is required")
	}
	if s.sessionService == nil {
		return fmt.Errorf("session service not configured")
	}

	// 1. Resolve the owning session by jti; revoke it only if it belongs to the
	// token's subject. A mismatch is logged and treated as not-found (fail-closed:
	// the jti is still blocklisted below, which only harms the presenter).
	if sess, err := s.sessionService.FindByJTI(ctx, jti); err != nil {
		if !stderrors.Is(err, ErrSessionNotFound) {
			slog.Warn("logout: jti lookup failed - refresh tokens for this session survive", "error", err)
		}
	} else if sess.TenantID != claimsTenantID || sess.UserID != claimsUserID {
		slog.Warn("logout: jti belongs to another subject - session not revoked",
			"tenant_id", claimsTenantID, "user_id", claimsUserID)
	} else {
		// 2. Revoke the refresh-token family first (same order as Logout).
		if err := s.tokenService.RevokeAllForSession(ctx, sess.ID); err != nil {
			slog.Warn("logout: refresh token revocation failed", "error", err)
		}
		if err := s.sessionService.Revoke(ctx, sess.ID); err != nil {
			return fmt.Errorf("revoke session: %w", err)
		}
		s.blocklistSessionJTIs(ctx, sess.ID.String())
	}

	// 3. Blocklist the jti so the gateway CAE check rejects the access token
	// even if the session lookup above failed.
	if s.jtiBlocklist != nil {
		blockExp := exp
		if blockExp.IsZero() || blockExp.Before(time.Now()) {
			blockExp = time.Now().Add(15 * time.Minute)
		}
		if err := s.jtiBlocklist.Revoke(ctx, jti, blockExp); err != nil {
			slog.Warn("logout: JTI blocklist write failed - access token survives until exp", "error", err)
		}
	}
	return nil
}

// getUserScopesAndPermissions resolves role names and fine-grained permissions separately.
// Returns: roles (e.g. "Administrator") for JWT roles claim,
//
//	permissions (e.g. "inventory:read") for JWT permissions claim.
//
// All permissions are explicit — no inheritance or admin bypass.
func (s *AuthService) getUserScopesAndPermissions(ctx context.Context, tenantID, userID uuid.UUID) (roles []string, permissions []string) {
	// (#452 R244) one combined login-context RTT replaces the 2 serial
	// roles+permissions calls; the SAME degradation semantics as before
	// (any failure or empty-roles -> baseline ["user"], nil) now decided
	// at ONE point instead of three (#353 collapse). Scope generation goes
	// through rolePairsToScopes - the shared charset+platform filter - so
	// the combined path cannot drift from GetUserRoles' privilege rules.
	if s.identityClient != nil {
		if lc, err := s.identityClient.GetUserLoginContext(ctx, tenantID, userID); err == nil && lc != nil && len(lc.Roles) > 0 {
			roles = rolePairsToScopes(tenantID, userID, lc.Roles)
			seen := make(map[string]bool, len(lc.Permissions))
			permissions = make([]string, 0, len(lc.Permissions))
			for _, p := range lc.Permissions {
				if p.Key != "" && !seen[p.Key] {
					seen[p.Key] = true
					permissions = append(permissions, p.Key)
				}
			}
			return roles, permissions
		} else if err != nil {
			slog.Error("identity login-context degraded: baseline scopes fallback", "user_id", userID, "err", err)
		}
	}
	return []string{"user"}, nil
}

// getUserScopes is kept for backward compatibility with callers that only need the merged list.
func (s *AuthService) getUserScopes(ctx context.Context, tenantID, userID uuid.UUID) []string {
	roles, _ := s.getUserScopesAndPermissions(ctx, tenantID, userID)
	return roles
}

// writeJTI is a nil-safe helper that writes the JTI + token expiry back to the session record.
// Best-effort: errors are logged but never block the login/refresh flow.
func (s *AuthService) writeJTI(ctx context.Context, sessionID uuid.UUID, jti string, expiresIn int) {
	if s.sessionService == nil || jti == "" {
		return
	}
	_ = s.sessionService.UpdateSessionJTI(ctx, sessionID, jti, time.Now().Add(time.Duration(expiresIn)*time.Second))
}

// Register creates a new user credential.
func (s *AuthService) Register(ctx context.Context, tenantID uuid.UUID, userID uuid.UUID, username, password string) error {
	// 1. Validate password against policy
	if err := s.passwordService.Validate(password); err != nil {
		return err
	}

	// 2. Check if credential already exists (CreateUserFromSocial may have created one with random password)
	existing, err := s.credentialRepo.FindByIDentifier(ctx, tenantID, username)
	if err != nil {
		return fmt.Errorf("check existing credential: %w", err)
	}

	// 3. Hash password
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return err
	}

	if existing != nil {
		// Credential exists (created by CreateUserFromSocial with random password) — update it with real password
		if err := s.credentialRepo.UpdateSecret(ctx, tenantID, existing.ID, hash); err != nil {
			return fmt.Errorf("update credential secret: %w", err)
		}
		return nil
	}

	cred := &domain.Credential{
		TenantID:   tenantID,
		UserID:     userID,
		Type:       domain.CredentialPassword,
		Identifier: username,
		Secret:     hash,
		Enabled:    true,
	}
	if err := s.credentialRepo.Create(ctx, cred); err != nil {
		// Catch DB unique constraint violation (race condition between
		// check and create). PostgreSQL SQLSTATE 23505 = unique_violation.
		var pgErr *pgconn.PgError
		if stderrors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrCredentialAlreadyExists
		}
		return fmt.Errorf("create credential: %w", err)
	}
	return nil
}

// Refresh validates a refresh token, rotates it, and issues a new access token.
func (s *AuthService) SetEmailSender(sender PasswordResetEmailSender) {
	s.emailSender = sender
}

// IdentityClient returns the identity client for external use.
func (s *AuthService) IdentityClient() IdentityClient {
	return s.identityClient
}

func (s *AuthService) ForgotPassword(ctx context.Context, tenantID uuid.UUID, email string) error {
	// Rate limit: 1 password reset per email per 60 seconds (prevents email bombing).
	if s.rateLimiter != nil && s.rateLimiter.rdb != nil {
		rateKey := fmt.Sprintf("ggid:forgotpw_rate:%s:%s", tenantID, hashToken(email))
		set, err := s.rateLimiter.rdb.SetNX(ctx, rateKey, "1", 60*time.Second).Result()
		// (#288 R117) the guard previously refused only on err==nil&&!set:
		// a Redis error silently skipped the limiter on a pre-auth public
		// endpoint - unlimited reset emails under exactly the degraded
		// conditions the guard exists for. Fail closed.
		if err != nil {
			return stderrors.New("rate limiter unavailable; try again shortly")
		}
		if !set {
			return nil // silently ignore rate-limited requests (don't leak info)
		}
	}

	// 1. Look up credential by identifier (username or email)
	cred, err := s.credentialRepo.FindByIDentifier(ctx, tenantID, email)
	if err != nil {
		slog.Error("ForgotPassword: FindByIdentifier error", "identifier", "[redacted]", "error", err)
		return err
	}

	// 1a. If not found by identifier, try via identity service (email → username)
	if cred == nil && s.identityClient != nil {
		user, err := s.identityClient.GetUser(ctx, tenantID, email)
		if err != nil {
			slog.Error("ForgotPassword: identity lookup error", "email", "[redacted]", "error", err)
			return nil // Don't reveal
		}
		if user != nil {
			// Try with username from identity service
			cred, err = s.credentialRepo.FindByIDentifier(ctx, tenantID, user.Username)
			if err != nil {
				slog.Error("ForgotPassword: credential lookup by username error", "username", "[redacted]", "error", err)
				return nil
			}
		}
	}

	// Don't reveal whether the email exists
	if cred == nil {
		slog.Info("ForgotPassword: user not found", "identifier", "[redacted]")
		return nil
	}
	slog.Info("ForgotPassword: user found, issuing reset token", "user_id", cred.UserID)

	// 2. Issue a reset token
	token, err := s.passwordService.IssueResetToken(ctx, cred.UserID, tenantID)
	if err != nil {
		return err
	}

	// 3. Send reset email if email sender is configured
	slog.Info("ForgotPassword: checking email sender", "sender_nil", s.emailSender == nil)
	if s.emailSender != nil {
		resetURL := fmt.Sprintf("%s/reset-password?token=%s", consoleBaseURL(), token)
		body := fmt.Sprintf("You requested a password reset.\n\nClick the link below to reset your password:\n%s\n\nIf you didn't request this, ignore this email.", resetURL)
		// (#315 R130) deliver asynchronously, mirroring the R313 registration
		// fix: awaiting the SMTP ladder inline made the hit path take
		// seconds-to-minutes while the miss path returned instantly - a
		// measurable account-enumeration channel on an unauthenticated
		// endpoint. Background ctx: the request ctx dies with the response.
		msg, addr := body, email
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("reset email goroutine panic", "recover", rec)
				}
			}()
			sendCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := s.emailSender.Send(sendCtx, addr, "Password Reset - GGID", msg); err != nil {
				slog.Error("ForgotPassword: failed to send reset email", "email", "[redacted]", "error", err)
			} else {
				slog.Info("ForgotPassword: reset email sent", "email", maskEmail(addr))
			}
		}()
	}

	return nil
}

// ResetPassword completes the password reset flow using a reset token.
func (s *AuthService) ResetPassword(ctx context.Context, resetToken, newPassword string) error {
	// 0. (#367 R175) validate the POLICY shape of the new password BEFORE
	// consuming the token: ConsumeResetToken is a destructive GETDEL, so a
	// merely-weak first attempt used to burn the link and the corrected
	// retry then answered 'invalid or expired' - conflating the user's own
	// failed attempt with a forged/expired token. Validate is a pure policy
	// read and does not touch the token. (CheckHistory needs tenantID/userID
	// from the consume, so only Validate hoists.)
	if err := s.passwordService.Validate(newPassword); err != nil {
		return err
	}

	// 1. Consume reset token
	tenantID, userID, err := s.passwordService.ConsumeResetToken(ctx, resetToken)
	if err != nil {
		return err
	}

	// 2. Find credential
	cred, err := s.credentialRepo.FindByUserID(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if cred == nil {
		return fmt.Errorf("credential not found for user")
	}

	// 3. Check password history
	if err := s.passwordService.CheckHistory(ctx, tenantID, userID, newPassword); err != nil {
		return err
	}

	// 4. Set new password
	if err := s.passwordService.SetPassword(ctx, cred, newPassword); err != nil {
		return err
	}

	// 5. Revoke all sessions (force re-login everywhere)
	if err := s.sessionService.RevokeAllForUser(ctx, tenantID, userID, uuid.Nil); err != nil {
		// (#180 R71) the gateway does NOT consult sessions.revoked_at, so
		// after a failed revoke every existing session's JWT stays fully
		// valid for its remaining TTL while the fresh password coexists
		// with them. Failing the whole reset here would strand the user
		// with a changed password and an unclear error, so: loud operator
		// signal + keep the success (caller can force-revoke via admin).
		slog.Error("reset: session revocation failed - existing sessions SURVIVE the password reset", "tenant_id", tenantID, "user_id", userID, "error", err)
	}

	// 6. SECURITY: Clear trusted devices so MFA bypass can't survive password reset.
	if s.rateLimiter != nil && s.rateLimiter.rdb != nil {
		pattern := fmt.Sprintf("ggid:trusted_device:%s:%s:*", tenantID, userID)
		iter := s.rateLimiter.rdb.Scan(ctx, 0, pattern, 100).Iterator()
		var keys []string
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if len(keys) > 0 {
			s.rateLimiter.rdb.Del(ctx, keys...)
		}
	}
	return nil
}

// ChangePassword changes the password for an authenticated user.
func (s *AuthService) ChangePassword(ctx context.Context, tenantID, userID uuid.UUID, oldPassword, newPassword string) error {
	// 1. Find credential
	cred, err := s.credentialRepo.FindByUserID(ctx, tenantID, userID)
	if err != nil {
		return err
	}
	if cred == nil {
		return fmt.Errorf("credential not found")
	}

	// 2. Verify old password
	match, err := crypto.VerifyPassword(oldPassword, cred.Secret)
	if err != nil || !match {
		return ErrInvalidCredentials
	}

	// 3. Check password history
	if err := s.passwordService.CheckHistory(ctx, tenantID, userID, newPassword); err != nil {
		return err
	}

	// 4. Set new password
	if err := s.passwordService.SetPassword(ctx, cred, newPassword); err != nil {
		return err
	}

	// SECURITY: Invalidate all existing sessions after password change.
	// This ensures stolen sessions are terminated when a user changes their password.
	// (#205 R80) match the #180/#71 ResetPassword treatment: the password HAS
	// changed, so failing the request would mislead the user into retrying -
	// but a failed revocation means stolen sessions SURVIVE, which the
	// operator must see loudly. Same for the trusted-device clear below.
	if s.sessionService != nil {
		if err := s.sessionService.RevokeAllForUser(ctx, tenantID, userID, uuid.Nil); err != nil {
			slog.Error("change_password: session revocation failed - existing sessions SURVIVE the password change", "tenant_id", tenantID, "user_id", userID, "error", err)
		}
	}
	// SECURITY: Clear trusted devices — prevents MFA bypass after password change.
	if s.rateLimiter != nil && s.rateLimiter.rdb != nil {
		pattern := fmt.Sprintf("ggid:trusted_device:%s:%s:*", tenantID, userID)
		iter := s.rateLimiter.rdb.Scan(ctx, 0, pattern, 100).Iterator()
		var keys []string
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if err := iter.Err(); err != nil {
			slog.Error("change_password: trusted-device scan failed - MFA bypass may SURVIVE the password change", "tenant_id", tenantID, "user_id", userID, "error", err)
		}
		if len(keys) > 0 {
			if err := s.rateLimiter.rdb.Del(ctx, keys...).Err(); err != nil {
				slog.Error("change_password: trusted-device clear failed - MFA bypass may SURVIVE the password change", "tenant_id", tenantID, "user_id", userID, "keys", len(keys), "error", err)
			}
		}
	}
	return nil
}

// ListSessions returns all active sessions for a user.
func (s *AuthService) ListSessions(ctx context.Context, tenantID, userID uuid.UUID) ([]*domain.Session, error) {
	return s.sessionService.ListByUser(ctx, tenantID, userID)
}

// RevokeSession revokes a specific session and its refresh tokens.
func (s *AuthService) RevokeSession(ctx context.Context, sessionID uuid.UUID) error {
	// Revoke all refresh tokens for this session
	if err := s.tokenService.RevokeAllForSession(ctx, sessionID); err != nil {
		return err
	}
	return s.sessionService.Revoke(ctx, sessionID)
}

// RevokeSessionScoped revokes a session after verifying it belongs to the caller's tenant and user.
func (s *AuthService) RevokeSessionScoped(ctx context.Context, sessionID uuid.UUID, tenantIDStr string, callerUserIDStr string) error {
	// Verify session belongs to caller's tenant via session service
	session, err := s.sessionService.FindByID(ctx, sessionID)
	if err != nil || session == nil {
		return fmt.Errorf("session not found")
	}
	if session.TenantID.String() != tenantIDStr {
		return fmt.Errorf("session does not belong to caller's tenant")
	}
	// SECURITY: verify session belongs to the caller (or caller is admin — checked at HTTP layer).
	if callerUserIDStr != "" && session.UserID.String() != callerUserIDStr {
		return fmt.Errorf("session does not belong to caller")
	}
	return s.RevokeSession(ctx, sessionID)
}

// CleanupExpired removes expired sessions. Intended to be called by a background goroutine.
func (s *AuthService) CleanupExpired(ctx context.Context) (int64, error) {
	return s.sessionService.CleanupExpired(ctx, 7*24*time.Hour)
}

// LoginMFA completes the MFA challenge during login.
// It re-authenticates the user (to get the userID), verifies the TOTP code,
// and then issues the full token set.
func (s *AuthService) MFAService() *MFAService { return s.mfaService }

// KeyProvider returns the JWT signing key provider.
func (s *AuthService) KeyProvider() crypto.KeyProvider {
	return s.tokenService.Provider()
}

// JWTIssuer returns the JWT issuer claim value.
func (s *AuthService) JWTIssuer() string {
	return s.tokenService.jwtIssuer
}

// JWTAudience returns the JWT audience claim value.
func (s *AuthService) JWTAudience() string {
	return s.tokenService.jwtAudience
}

// JWTTTL returns the access token time-to-live.
func (s *AuthService) JWTTTL() time.Duration {
	return s.tokenService.jwtTTL
}

// GetUserScopesAndPermissions returns role names and fine-grained permissions for a user.
func (s *AuthService) GetUserScopesAndPermissions(ctx context.Context, tenantID, userID uuid.UUID) (roles []string, permissions []string) {
	return s.getUserScopesAndPermissions(ctx, tenantID, userID)
}

// LoginWithBackupCode authenticates a user with password + backup code (alternative MFA factor).
// The backup code is consumed (single-use) upon successful verification.
func (s *AuthService) LookupUser(ctx context.Context, tenantID uuid.UUID, identifier string) (*UserInfo, error) {
	return s.identityClient.GetUser(ctx, tenantID, identifier)
}

// LookupCredential retrieves a credential by user ID for rehash operations.
func (s *AuthService) LookupCredential(ctx context.Context, tenantID, userID uuid.UUID) (*domain.Credential, error) {
	return s.credentialRepo.FindByUserID(ctx, tenantID, userID)
}

// UpdateCredentialSecret updates a user's password hash in the database.
// Used by transparent rehashing to replace legacy hashes with Argon2id.
func (s *AuthService) UpdateCredentialSecret(ctx context.Context, tenantID, userID uuid.UUID, newHash string) error {
	cred, err := s.credentialRepo.FindByUserID(ctx, tenantID, userID)
	if err != nil {
		return fmt.Errorf("lookup credential for rehash: %w", err)
	}
	if cred == nil {
		return fmt.Errorf("credential not found for user %s", userID)
	}
	return s.credentialRepo.UpdateSecret(ctx, tenantID, cred.ID, newHash)
}

// --- Email Verification ---

// VerifyEmailToken validates an email verification token.
func (s *AuthService) VerifyEmailToken(ctx context.Context, token string) (uuid.UUID, uuid.UUID, string, error) {
	if s.emailService == nil {
		return uuid.Nil, uuid.Nil, "", fmt.Errorf("email service not configured")
	}
	return s.emailService.VerifyEmailToken(ctx, token)
}

// PasswordPolicy returns the current password policy configuration.
func (s *AuthService) PasswordPolicy() conf.PasswordPolicy { return s.policySnapshot() }

// UpdatePasswordPolicy updates runtime-configurable password policy fields.
// Only non-nil fields are applied; nil fields keep their current value.
func (s *AuthService) UpdatePasswordPolicy(minLen *int, reqUpper, reqLower, reqDigit, reqSpecial *bool, blacklist []string) error {
	// (R486 sa-63 NEW-1) whole RMW under the write lock - two concurrent
	// admin PUTs used to read-modify-write past each other (lost update).
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	// (R486 sa-64 note) snapshot WITHOUT policySnapshot(): its fallback leg
	// takes policyMu.RLock, which self-deadlocks on Go's non-reentrant
	// RWMutex when ps == nil and we already hold the write lock.
	var policy conf.PasswordPolicy
	if s.passwordService != nil {
		policy = s.passwordService.GetPolicy()
	} else if s.cfg != nil {
		policy = s.cfg.Password
	}
	if minLen != nil {
		if *minLen < 1 || *minLen > 128 {
			return fmt.Errorf("min_length must be between 1 and 128")
		}
		policy.MinLength = *minLen
	}
	if reqUpper != nil {
		policy.RequireUpper = *reqUpper
	}
	if reqLower != nil {
		policy.RequireLower = *reqLower
	}
	if reqDigit != nil {
		policy.RequireDigit = *reqDigit
	}
	if reqSpecial != nil {
		policy.RequireSpecial = *reqSpecial
	}
	if blacklist != nil {
		policy.Blacklist = blacklist
	}
	s.setPasswordPolicyLocked(policy)
	return nil
}

// --- Per-Tenant MFA Enforcement ---

// IsForceMFA checks if a tenant enforces MFA for all users.
func (s *AuthService) IsForceMFA(ctx context.Context, tenantID uuid.UUID) bool {
	key := fmt.Sprintf("ggid:force_mfa:%s", tenantID)
	val, err := s.rateLimiter.rdb.Get(ctx, key).Result()
	if err != nil {
		return false
	}
	return val == "true"
}

// SetForceMFA enables or disables per-tenant MFA enforcement.
func (s *AuthService) SetForceMFA(ctx context.Context, tenantID uuid.UUID, enabled bool) error {
	key := fmt.Sprintf("ggid:force_mfa:%s", tenantID)
	if enabled {
		// TTL of 365 days to prevent permanent key residue after tenant deletion.
		return s.rateLimiter.rdb.Set(ctx, key, "true", 365*24*time.Hour).Err()
	}
	return s.rateLimiter.rdb.Del(ctx, key).Err()
}

// --- Account Lockout ---

// IsAccountLocked checks if an account is locked due to too many failed attempts.
func (s *AuthService) IsAccountLocked(ctx context.Context, tenantID uuid.UUID, identifier string) bool {
	key := fmt.Sprintf("ggid:lockout:%s:%s", tenantID, strings.ToLower(identifier))
	count, err := s.rateLimiter.rdb.Get(ctx, key).Int()
	if err != nil {
		return false
	}
	return count >= s.policySnapshot().MaxAttempts
}

// RemainingLoginAttempts returns how many more failed attempts before lockout.
func (s *AuthService) RemainingLoginAttempts(ctx context.Context, tenantID uuid.UUID, identifier string) int {
	key := fmt.Sprintf("ggid:lockout:%s:%s", tenantID, strings.ToLower(identifier))
	count, err := s.rateLimiter.rdb.Get(ctx, key).Int()
	if err != nil || count < 0 {
		count = 0
	}
	remaining := s.policySnapshot().MaxAttempts - count
	if remaining < 0 {
		remaining = 0
	}
	return remaining
}

// MaxLoginAttempts returns the configured max failed login attempts before lockout.
func (s *AuthService) MaxLoginAttempts() int {
	if n := s.policySnapshot().MaxAttempts; n > 0 {
		return n
	}
	return 5
}

// LockoutDurationSeconds returns the configured lockout duration in seconds.
func (s *AuthService) LockoutDurationSeconds() int {
	if d := s.policySnapshot().LockDuration; d > 0 {
		return int(d.Seconds())
	}
	return 1800 // 30 minutes default
}

// lockoutIncrScript (#193 R76) atomically increments a lockout counter and
// sets the TTL on first increment. A split INCR→EXPIRE is not atomic and the
// old code IGNORED the EXPIRE error - one transient failure (or an
// unconfigured LockDuration → Expire(key, 0) erroring) left ggid:lockout:*
// without a TTL forever, letting an attacker permanently lock any known
// account after 5 cumulative failures. Mirrors the already-correct pattern
// in email_lockout.go.
var lockoutIncrScript = redis.NewScript(`
	local count = redis.call('INCR', KEYS[1])
	if count == 1 then
		redis.call('EXPIRE', KEYS[1], tonumber(ARGV[1]))
	end
	return count
`)

// RecordFailedLogin increments the failed attempt counter and locks if threshold reached.
func (s *AuthService) RecordFailedLogin(ctx context.Context, tenantID uuid.UUID, identifier string) error {
	key := fmt.Sprintf("ggid:lockout:%s:%s", tenantID, strings.ToLower(identifier))
	ttl := s.LockoutDurationSeconds() // >0 guaranteed (1800 fallback)
	count, err := lockoutIncrScript.Run(ctx, s.rateLimiter.rdb, []string{key}, ttl).Int64()
	if err != nil {
		return fmt.Errorf("increment lockout counter: %w", err)
	}
	_ = count
	return nil
}

// ResetFailedLogins clears the failed attempt counter after successful login.
func (s *AuthService) ResetFailedLogins(ctx context.Context, tenantID uuid.UUID, identifier string) error {
	// (#788 E3 R33) the Redis Del error was swallowed here - callers could
	// not tell a failed reset from a successful one.
	key := fmt.Sprintf("ggid:lockout:%s:%s", tenantID, strings.ToLower(identifier))
	if s.rateLimiter == nil || s.rateLimiter.rdb == nil {
		return nil
	}
	return s.rateLimiter.rdb.Del(ctx, key).Err()
}

// ResetLoginAttempts clears ALL brute-force counters for a username across
// all identifier variants (username, email, IP+username). Used by admin API.
func (s *AuthService) ResetLoginAttempts(ctx context.Context, username string) error {
	if s.rateLimiter == nil || s.rateLimiter.rdb == nil {
		return nil
	}
	// Clear by username and by email patterns.
	// Keys are ggid:lockout:{tenantID}:{identifier}.
	// Since we don't know the tenantID here, we scan with pattern.
	pattern := fmt.Sprintf("ggid:lockout:*:%s", username)
	iter := s.rateLimiter.rdb.Scan(ctx, 0, pattern, 100).Iterator()
	var keys []string
	for iter.Next(ctx) {
		keys = append(keys, iter.Val())
	}
	// Also try lowercase variant.
	patternLower := fmt.Sprintf("ggid:lockout:*:%s", strings.ToLower(username))
	iterLower := s.rateLimiter.rdb.Scan(ctx, 0, patternLower, 100).Iterator()
	for iterLower.Next(ctx) {
		keys = append(keys, iterLower.Val())
	}
	if len(keys) > 0 {
		s.rateLimiter.rdb.Del(ctx, keys...)
	}
	return nil
}

// --- Magic Link (Passwordless Login) ---

// IssueMagicLink generates a one-time magic link token for passwordless login.
// The token is stored in Redis with a 15-minute TTL.
// Returns the plaintext token (to be embedded in an email link).
func (s *AuthService) IssueMagicLink(ctx context.Context, tenantID, userID uuid.UUID, email string) (string, error) {
	// Rate limit: 1 magic link per email per 60 seconds (prevents email bombing).
	if s.rateLimiter != nil && s.rateLimiter.rdb != nil {
		rateKey := fmt.Sprintf("ggid:magiclink_rate:%s:%s", tenantID, hashToken(email))
		set, err := s.rateLimiter.rdb.SetNX(ctx, rateKey, "1", 60*time.Second).Result()
		// (#288 R117) same fail-open family as forgotpw: Redis error
		// skipped the limiter entirely. Fail closed.
		if err != nil {
			return "", fmt.Errorf("rate limiter unavailable; try again shortly")
		}
		if !set {
			return "", fmt.Errorf("rate limit: please wait before requesting another magic link")
		}
	}

	token, err := crypto.GenerateRandomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate magic link token: %w", err)
	}

	tokenHash := hashToken(token)
	key := fmt.Sprintf("ggid:magiclink:%s", tokenHash)
	val := fmt.Sprintf("%s:%s:%s", tenantID, userID, email)

	if err := s.rateLimiter.rdb.Set(ctx, key, val, 15*time.Minute).Err(); err != nil {
		return "", fmt.Errorf("store magic link token: %w", err)
	}

	return token, nil
}

// VerifyMagicLink validates a magic link token and issues JWT tokens.
func (s *AuthService) CheckSessionTimeout(ctx context.Context, sessionID uuid.UUID, createdAt time.Time) error {
	if s.cfg.SessionTimeout.AbsoluteTimeout > 0 {
		if time.Since(createdAt) > s.cfg.SessionTimeout.AbsoluteTimeout {
			return ErrSessionExpired
		}
	}

	if s.cfg.SessionTimeout.IdleTimeout > 0 {
		activityKey := fmt.Sprintf("ggid:session_activity:%s", sessionID)
		lastActiveStr, err := s.rateLimiter.rdb.Get(ctx, activityKey).Result()
		if err == nil {
			lastActive, err := time.Parse(time.RFC3339, lastActiveStr)
			if err == nil && time.Since(lastActive) > s.cfg.SessionTimeout.IdleTimeout {
				return ErrSessionExpired
			}
		} else if !stderrors.Is(err, redis.Nil) {
			// (R64 sa-127) redis.Nil is the legitimate "no activity yet" miss;
			// any other error means the idle-timeout check is silently
			// degraded (stale sessions pass) for this request. Fail-open is
			// kept deliberately (failing closed would log out every user
			// during a Redis blip) but it must leave a signal behind
			// (#852/#307 pattern).
			slog.Warn("session idle-timeout check degraded (Redis read failed - stale sessions pass this window)", "error", err, "session_id", sessionID)
		}
		now := time.Now().Format(time.RFC3339)
		ttl := s.cfg.SessionTimeout.IdleTimeout
		if ttl == 0 {
			ttl = 30 * time.Minute
		}
		s.rateLimiter.rdb.Set(ctx, activityKey, now, ttl)
	}
	return nil
}

// --- Brute Force Protection (Sliding Window) ---

// CheckBruteForce validates login frequency using a dual-dimension sliding window:
//   - Per IP: max 20 requests per minute
//   - Per username: max 10 requests per hour
func (s *AuthService) CheckBruteForce(ctx context.Context, tenantID uuid.UUID, ip, username string) error {
	ipKey := fmt.Sprintf("ggid:bf:ip:%s", ip)
	if err := s.slidingWindowCheck(ctx, ipKey, 20, time.Minute); err != nil {
		return err
	}
	userKey := fmt.Sprintf("ggid:bf:user:%s:%s", tenantID, username)
	if err := s.slidingWindowCheck(ctx, userKey, 10, time.Hour); err != nil {
		return err
	}
	return nil
}

func (s *AuthService) slidingWindowCheck(ctx context.Context, key string, limit int, window time.Duration) error {
	now := time.Now().UnixNano()
	cutoff := now - window.Nanoseconds()

	pipe := s.rateLimiter.rdb.Pipeline()
	pipe.ZRemRangeByScore(ctx, key, "0", fmt.Sprintf("%d", cutoff))
	pipe.ZAdd(ctx, key, redis.Z{Score: float64(now), Member: now})
	countCmd := pipe.ZCard(ctx, key)
	pipe.Expire(ctx, key, window+time.Second)

	_, err := pipe.Exec(ctx)
	if err != nil {
		return fmt.Errorf("sliding window rate limit: %w", err)
	}

	if countCmd.Val() > int64(limit) {
		return ErrRateLimited
	}
	return nil
}

// --- Trusted Device (MFA bypass) ---

const trustedDeviceTTL = 30 * 24 * time.Hour // 30 days

// RememberTrustedDevice stores a device fingerprint as trusted for a user.
// When this user logs in from the same device within 30 days, MFA is skipped.
func (s *AuthService) RememberTrustedDevice(ctx context.Context, userID uuid.UUID, fingerprint, deviceName string) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return fmt.Errorf("tenant context required: %w", err)
	}

	key := fmt.Sprintf("ggid:trusted_device:%s:%s:%s", tc.TenantID, userID, fingerprint)
	val := fmt.Sprintf("%s:%d", deviceName, time.Now().Unix())
	return s.rateLimiter.rdb.Set(ctx, key, val, trustedDeviceTTL).Err()
}

// IsTrustedDevice checks if a device fingerprint is trusted and within the 30-day window.
func (s *AuthService) IsTrustedDevice(ctx context.Context, tenantID, userID uuid.UUID, fingerprint string) bool {
	key := fmt.Sprintf("ggid:trusted_device:%s:%s:%s", tenantID, userID, fingerprint)
	_, err := s.rateLimiter.rdb.Get(ctx, key).Result()
	return err == nil
}

// --- Password History Summary ---

// GetPasswordHistory returns a summary of stored password hashes for a user.
func (s *AuthService) GetPasswordHistory(ctx context.Context, userID uuid.UUID) ([]map[string]any, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("tenant context required: %w", err)
	}
	policy := s.passwordService.GetPolicy()
	history, err := s.passwordService.credentialRepo.GetHistory(ctx, tc.TenantID, userID, policy.HistoryCount)
	if err != nil {
		return nil, err
	}

	result := make([]map[string]any, 0, len(history))
	for _, h := range history {
		hashPrefix := h.Secret
		if len(hashPrefix) > 12 {
			hashPrefix = hashPrefix[:12] + "..."
		}
		result = append(result, map[string]any{
			"id":          h.ID.String(),
			"created_at":  h.CreatedAt.Format(time.RFC3339),
			"hash_prefix": hashPrefix,
		})
	}
	return result, nil
}

// GenerateWebAuthnChallenge generates a random challenge for WebAuthn flows.
func (s *AuthService) GenerateWebAuthnChallenge(ctx context.Context) (string, error) {
	return crypto.GenerateRandomToken(32)
}

// GetPasswordService returns the password service (may be nil if not configured).
func (s *AuthService) GetPasswordService() *PasswordService {
	return s.passwordService
}

// maskEmail redacts the local part of an email address for safe logging.
// e.g. "alice@example.com" → "al***@example.com"
func maskEmail(email string) string {
	at := strings.Index(email, "@")
	if at <= 0 {
		return "[redacted]"
	}
	prefix := email[:at]
	if len(prefix) <= 2 {
		return prefix + "***" + email[at:]
	}
	return prefix[:2] + "***" + email[at:]
}
