package service

// Password grant (RFC 6749 §4.3) and MFA helpers for OAuthService.
// Extracted from oauth_service.go for maintainability.

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"

	"github.com/google/uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// errInvalidBackupCode is the BUSINESS failure sentinel (empty code, no
// row matches, or the used-mark UPDATE lost the race). Everything else
// verifyBackupCode returns is infra (#899 R33) and must surface as
// Internal instead of masquerading as a bad code.
var errInvalidBackupCode = stderrors.New("invalid backup code")

// ErrEmailVerificationRequired is returned by PasswordGrant when the password
// was right but the account's email is not verified and the deployment
// requires it (conf.Config.RequireEmailVerification). The token endpoint
// answers with an invalid_grant that carries email_verification_required.
var ErrEmailVerificationRequired = errors.New(errors.ErrUnauthenticated, "email_verification_required")

func (s *OAuthService) PasswordGrant(ctx context.Context, req *PasswordGrantRequest) (*TokenResponse, error) {
	if req.Username == "" || req.Password == "" {
		return nil, errors.New(errors.ErrInvalidArgument, "username and password are required")
	}

	var tenantID uuid.UUID = req.TenantID

	client, clientErr := s.clientRepo.GetClientByID(ctx, tenantID, req.ClientID)
	if clientErr != nil {
		return nil, errors.Unauthenticated("client not found")
	}
	if !client.SupportsGrantType("password") {
		return nil, errors.InvalidArgument("client does not support password grant")
	}

	if client.IsConfidential() {
		if req.ClientSecret == "" {
			return nil, errors.Unauthenticated("client authentication required for confidential clients")
		}
		ok, _ := pkgcrypto.VerifyPassword(req.ClientSecret, client.ClientSecretHash)
		if !ok {
			return nil, errors.Unauthenticated("client authentication failed")
		}
	}

	if !client.Enabled {
		return nil, errors.InvalidArgument("client is disabled")
	}

	var userID uuid.UUID

	if s.pool != nil {
		var dbUserID uuid.UUID
		var credHash string
		var emailVerified bool
		err := s.pool.QueryRow(ctx, `
			SELECT u.id, c.secret, u.email_verified
			FROM users u
			JOIN credentials c ON c.user_id = u.id AND c.type = 'password'
			WHERE u.username = $1 AND u.tenant_id = $2 AND u.status = 'active'
			  AND c.enabled = true
			  AND (c.locked_until IS NULL OR c.locked_until < NOW())`,
			req.Username, req.TenantID).Scan(&dbUserID, &credHash, &emailVerified)
		if err != nil {
			return nil, errors.Unauthenticated("invalid credentials")
		}
		if credHash == "" {
			return nil, errors.Unauthenticated("invalid credentials")
		}

		ok, _ := pkgcrypto.VerifyPassword(req.Password, credHash)
		if !ok {
			// (#678 R62) the lockout write was swallowed (_, _ =) with zero
			// observability - a transient DB failure silently disabled the
			// 5-attempt lock counter while responses stayed ordinary
			// invalid-credentials. Mirror the local_provider canon (#671 R59).
			if _, werr := s.pool.Exec(ctx, `
				UPDATE credentials
				SET failed_attempts = failed_attempts + 1,
				    locked_until = CASE
				      WHEN failed_attempts >= 4 THEN NOW() + INTERVAL '15 minutes'
				      ELSE locked_until END,
				    updated_at = NOW()
				WHERE user_id = $1 AND tenant_id = $2 AND type = 'password'`,
				dbUserID, req.TenantID); werr != nil {
				slog.Warn("oauth lockout accounting failed - lockout degraded for this credential",
					"user_id", dbUserID, "tenant_id", req.TenantID, "error", werr)
			}
			return nil, errors.Unauthenticated("invalid credentials")
		}
		if _, rerr := s.pool.Exec(ctx, `
			UPDATE credentials
			SET failed_attempts = 0, locked_until = NULL, last_used_at = NOW(), updated_at = NOW()
			WHERE user_id = $1 AND tenant_id = $2 AND type = 'password'`,
			dbUserID, req.TenantID); rerr != nil {
			slog.Warn("oauth lockout reset failed", "user_id", dbUserID, "tenant_id", req.TenantID, "error", rerr)
		}

		// A right password is not enough when the deployment requires a
		// verified email: the mailed link must have been opened first. This
		// comes after the password check on purpose, so somebody who does not
		// know it learns nothing about the account. It is the flag the auth
		// service enforces on its own password login, and it reads the same
		// users.email_verified that opening the link sets.
		if s.requireEmailVerification && !emailVerified {
			return nil, ErrEmailVerificationRequired
		}
		userID = dbUserID
	} else {
		return nil, errors.New(errors.ErrInternal, "database not configured")
	}

	// (#220 R87) hoisted to function scope: the require_mfa CAP branch below
	// used to re-run this exact COUNT after it was already computed here.
	var mfaCount int
	if s.pool != nil {
		if err := s.pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM mfa_devices WHERE tenant_id = $1 AND user_id = $2 AND enabled = true AND verified_at IS NOT NULL`,
			tenantID, userID).Scan(&mfaCount); err != nil {
			// SECURITY (#223 R89): fail closed UNLESS GGID_ENV is explicitly
			// test/dev - same default as internal_auth.go and totp.go. The
			// old predicate (env != "" && ...) left every deployment with
			// GGID_ENV unset - the factory default - silently skipping MFA
			// on any DB error during login. mfa_devices has existed since
			// migration 001, so the historical "table may not exist" reason
			// for the dev carve-out is void.
			if env := os.Getenv("GGID_ENV"); env != "test" && env != "dev" {
				return nil, errors.New(errors.ErrInternal, "MFA check failed")
			}
		}
		if mfaCount > 0 {
			if req.MFACode == "" && req.BackupCode == "" {
				return nil, errors.New(errors.ErrUnauthenticated, "mfa_required")
			}
			if req.BackupCode != "" {
				bcID, bcErr := s.verifyBackupCode(ctx, tenantID, userID, req.BackupCode)
				if bcErr != nil {
					// (#899 R33) infra failures must not masquerade as "invalid
					// backup code": a DB transient told honest users their valid
					// code was wrong, with zero observability.
					if !stderrors.Is(bcErr, errInvalidBackupCode) {
						slog.Warn("backup code verification unavailable",
							"user_id", userID, "tenant_id", tenantID, "error", bcErr)
						return nil, errors.Internal("backup code verification", bcErr)
					}
					return nil, errors.New(errors.ErrUnauthenticated, "invalid backup code")
				}
				_ = bcID
			} else {
				var secret string
				qErr := s.pool.QueryRow(ctx,
					`SELECT secret FROM mfa_devices WHERE tenant_id = $1 AND user_id = $2 AND enabled = true AND verified_at IS NOT NULL LIMIT 1`,
					tenantID, userID).Scan(&secret)
				// (#899 R33) a scan error is infra, not "no device": the old code
				// only checked secret == "", so a DB fault turned a valid TOTP
				// user into "invalid mfa code" with no signal. ErrNoRows stays
				// the business empty-secret path.
				if qErr != nil && !stderrors.Is(qErr, pgx.ErrNoRows) {
					slog.Warn("mfa secret lookup failed",
						"user_id", userID, "tenant_id", tenantID, "error", qErr)
					return nil, errors.Internal("mfa secret lookup", qErr)
				}
				if secret != "" {
					dec, dErr := pkgcrypto.DecryptTOTPSecret(secret)
					if dErr != nil {
						return nil, errors.Internal("decrypt mfa secret", dErr)
					}
					secret = dec
				}
				if secret == "" || !validateTOTP(secret, req.MFACode) {
					return nil, errors.New(errors.ErrUnauthenticated, "invalid mfa code")
				}
			}
		}
	}

	capAction, capPolicy := s.evaluateConditionalAccess(ctx, tenantID, userID, req.Username)
	switch capAction {
	case "block", "deny":
		return nil, errors.Unauthenticated(fmt.Sprintf("access denied by policy: %s", capPolicy))
	case "require_step_up":
		// (#483 R273) this action is persistable (repo ValidateAction
		// accepts it) but had NO case here - a require_step_up policy
		// fell through and the token was issued on password alone,
		// silently bypassing the control. Fail-closed: until a real
		// step-up flow exists, demand the same second-factor evidence
		// as require_mfa.
		fallthrough
	case "require_mfa":
		if req.MFACode == "" && req.BackupCode == "" {
			return nil, errors.New(errors.ErrUnauthenticated,
				fmt.Sprintf("mfa required by policy: %s", capPolicy))
		}
		if req.BackupCode != "" {
			if _, err := s.verifyBackupCode(ctx, tenantID, userID, req.BackupCode); err != nil {
				// (#899 R33) same classification as the MFA arm above.
				if !stderrors.Is(err, errInvalidBackupCode) {
					slog.Warn("backup code verification unavailable",
						"user_id", userID, "tenant_id", tenantID, "error", err)
					return nil, errors.Internal("backup code verification", err)
				}
				return nil, errors.New(errors.ErrUnauthenticated, "invalid backup code")
			}
		}
		// (#220 R87) reuse the mfaCount computed above - identical query.
		if mfaCount == 0 {
			return nil, errors.New(errors.ErrUnauthenticated,
				fmt.Sprintf("mfa required by policy but no verified device: %s", capPolicy))
		}
	}

	permissions, permErr := s.fetchUserPermissions(ctx, tenantID, userID)
	if permErr != nil {
		// (#335 family) fail-closed: a DB error must not mint a token with
		// empty permission claims while returning success.
		return nil, errors.Internal("fetch user permissions", permErr)
	}
	// (#572-family R36) single round trip: names + keys used to be two
	// identical-join queries back-to-back on every login.
	roles, roleKeys, rolesErr := s.fetchUserRolesAndKeys(ctx, tenantID, userID)
	if rolesErr != nil {
		// (#335 R147) fail-closed: DB error must not mint a token with
		// empty role claims while returning success.
		return nil, errors.Internal("fetch user roles", rolesErr)
	}

	// SECURITY (#12): intersect requested scopes with the client's registered
	// scopes (same rule as the authorization_code grant) before safety
	// filtering - otherwise the password grant echoes any requested
	// non-admin scope verbatim, over-granting vs client registration.
	// Empty client.Scopes means unrestricted registration (no intersection).
	requestedScopes := req.Scope
	if len(client.Scopes) > 0 {
		requestedScopes = intersectScopes(req.Scope, client.Scopes)
	}
	filteredScopes := FilterSafeScopes(requestedScopes)
	scopeStr := strings.TrimSpace(joinScopes(filteredScopes) + " " + strings.Join(roleKeys, " "))
	// Map legacy "admin" scope to "tenant:admin" for gateway RBAC compatibility.
	scopeStr = normalizeAdminScope(scopeStr)

	now := time.Now()
	expiresAt := now.Add(s.accessTokenLifetime())

	claimsMap := jwt.MapClaims{
		"iss":         s.issuer,
		"sub":         userID.String(),
		"aud":         resolveAudience(req.Audience, req.ClientID),
		"iat":         now.Unix(),
		"exp":         expiresAt.Unix(),
		"jti":         uuid.New().String(),
		"tenant_id":   tenantID.String(),
		"scope":       scopeStr,
		"permissions": permissions,
		"roles":       roles,
	}

	token := jwt.NewWithClaims(s.signingMethod(), claimsMap)
	token.Header["kid"] = s.keyProvider.Metadata().KeyID
	signed, err := token.SignedString(s.keyProvider.Signer())
	if err != nil {
		return nil, fmt.Errorf("sign access token: %w", err)
	}

	resp := &TokenResponse{
		AccessToken: signed,
		TokenType:   "Bearer",
		ExpiresIn:   int(expiresAt.Sub(now).Seconds()),
		Scope:       scopeStr,
	}

	// (#21) Hoist session ID creation so the refresh token record can be
	// linked to the same session as the access token's jti INSERT below.
	sessionID := uuid.New()

	// (#24) Persist the session BEFORE issuing any tokens so the refresh
	// record can never reference a session row that failed to exist, and so
	// the INSERT lands with the tenant in ctx: sessions is RLS-FORCED
	// (migration 036) and the previous set_config(...,true) on an autocommit
	// Exec was transaction-local - it never covered this INSERT, which ran
	// with an empty app.tenant_id and was rejected by the RLS policy.
	if s.pool != nil {
		if p := s.rlsPool(); p != nil {
			tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tenantID})
			tokenJTI, _ := claimsMap["jti"].(string)
			_, sessionErr := rls.WithTenantExec(tctx, p, `
				INSERT INTO sessions (id, tenant_id, user_id, token_hash, jti, token_exp, ip_address, user_agent, expires_at, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, '')::inet, $8, $9, NOW())`,
				sessionID, tenantID, userID,
				// (#784 R31) hashTokenSHA256, not a "jwt:"+plaintext prefix: the
				// signed JWT's first 64 chars are full base64 header + payload
				// prefix - plaintext-derived material in a column named token_hash,
				// and a format that never intersects auth's sha256 hex rows.
				hashTokenSHA256(signed),
				tokenJTI, expiresAt,
				ctxIP(ctx), ctxUserAgent(ctx),
				expiresAt)
			if sessionErr != nil {
				slog.Warn("password grant: failed to create session record - session tracking degraded (fail-open per #21 design)", "error", sessionErr, "user_id", userID)
			} else {
				s.trackSessionJTI(ctx, sessionID.String(), tokenJTI, expiresAt)
			}
		}
	}

	if contains(filteredScopes, "offline_access") {
		// (#220 R87) reuse the client fetched at grant entry - the previous
		// re-fetch of the same (tenantID, req.ClientID) was a pure extra RTT.
		if client != nil && client.SupportsGrantType("refresh_token") {
			refreshPlain, err := s.issueRefreshTokenRecord(ctx, tenantID, client.ID, userID, sessionID, filteredScopes, "")
			if err != nil {
				return nil, err
			}
			resp.RefreshToken = refreshPlain
		}
	}

	return resp, nil
}

func validateTOTP(secret, code string) bool {
	if secret == "" || len(code) != 6 {
		return false
	}
	valid, err := totp.ValidateCustom(code, secret, time.Now().UTC(),
		totp.ValidateOpts{
			Period:    30,
			Skew:      1,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
	return err == nil && valid
}

func (s *OAuthService) verifyBackupCode(ctx context.Context, tenantID, userID uuid.UUID, code string) (uuid.UUID, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return uuid.Nil, errInvalidBackupCode
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, code_hash FROM backup_codes WHERE tenant_id = $1 AND user_id = $2 AND used_at IS NULL LIMIT 20`,
		tenantID, userID)
	if err != nil {
		return uuid.Nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var hash string
		if err := rows.Scan(&id, &hash); err != nil {
			// (#863 R64) silent skip made a valid backup code permanently
			// unusable with no signal (#854 family, read side).
			return uuid.Nil, fmt.Errorf("scan backup code row: %w", err)
		}
		// (#720 R76) deterministic hmac1 rows match with one constant-time
		// compare (kills the serial-argon2 amplification: a wrong code used
		// to burn up to 10 argon2 verifications ≈ 2-8s CPU per request on
		// this password-grant path). Legacy argon2 rows (pre-R76) keep the
		// slow path until the user regenerates codes (rotation deletes old
		// rows), so the amplification window closes as users rotate.
		if pkgcrypto.MatchBackupCodeHash(code, hash) {
			tag, execErr := s.pool.Exec(ctx, `UPDATE backup_codes SET used_at = $1 WHERE id = $2 AND used_at IS NULL`, time.Now().UTC(), id)
			if execErr != nil {
				return uuid.Nil, execErr
			}
			if tag.RowsAffected() == 0 {
				return uuid.Nil, errInvalidBackupCode
			}
			return id, nil
		}
		if pkgcrypto.IsLegacyBackupCodeHash(hash) {
			if ok, _ := pkgcrypto.VerifyPassword(code, hash); ok {
				tag, execErr := s.pool.Exec(ctx, `UPDATE backup_codes SET used_at = $1 WHERE id = $2 AND used_at IS NULL`, time.Now().UTC(), id)
				if execErr != nil {
					return uuid.Nil, execErr
				}
				if tag.RowsAffected() == 0 {
					return uuid.Nil, errInvalidBackupCode
				}
				return id, nil
			}
		}
	}
	// (#899 R33) #495/#496 family: iteration interrupted by a dropped
	// connection ended the loop early and a VALID backup code was judged
	// invalid. Surface it so the call site classifies it as infra.
	if err := rows.Err(); err != nil {
		return uuid.Nil, fmt.Errorf("iterate backup codes: %w", err)
	}
	return uuid.Nil, errInvalidBackupCode
}
