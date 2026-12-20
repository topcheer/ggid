package service

// Refresh token grant methods for OAuthService.
// Extracted from oauth_service.go.

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"crypto/sha256"
	"encoding/base64"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *OAuthService) RefreshToken(ctx context.Context, req *RefreshTokenRequest) (*TokenResponse, error) {
	// 1. Look up the client.
	client, err := s.clientRepo.GetClientByID(ctx, req.TenantID, req.ClientID)
	if err != nil {
		return nil, errors.Unauthenticated("client authentication failed")
	}

	// 2. Verify client secret for confidential clients.
	//    RFC 6749 §2.3: If token_endpoint_auth_method is "none", skip secret.
	if client.IsConfidential() && client.TokenEndpointAuthMethod != "none" {
		ok, _ := pkgcrypto.VerifyPassword(req.ClientSecret, client.ClientSecretHash)
		if !ok {
			return nil, errors.Unauthenticated("invalid client credentials")
		}
	}

	// 3. Reject disabled clients - disabling a client must immediately stop
	//    all token issuance, including refresh-token rotation.
	if !client.Enabled {
		return nil, errors.InvalidArgument("client is disabled")
	}

	// 4. Verify grant type.
	if !client.SupportsGrantType("refresh_token") {
		return nil, errors.InvalidArgument("client does not support refresh_token grant")
	}

	// 4. Hash the refresh token and look it up.
	tokenHash := hashTokenSHA256(req.RefreshToken)
	var fromAuthStore bool
	record, err := s.tokenRepo.GetRefreshToken(ctx, req.TenantID, tokenHash)
	if err != nil || record == nil {
		// Fallback: check if this is a refresh token issued by the Auth service.
		// Auth service stores tokens in Redis with key "ggid:rt:{sha256_hex}".
		if s.rdb != nil {
			authRecord, authErr := s.lookupAuthRefreshToken(ctx, req.TenantID, tokenHash, req.RefreshToken, client.ID)
			// (#34) Infra-class failure must NOT fall through to the generic
			// invalid-token 400: the lookup already consumed the one-time
			// Redis entry, so a DB outage bricks the token through no fault
			// of the client - propagate as 500-class so clients/metrics can
			// distinguish and retry appropriately. Plain errors (not-found,
			// tenant mismatch, invalid id) keep the 400 fall-through.
			if gerr, ok := errors.AsGGIDError(authErr); ok && gerr.Code == errors.ErrInternal {
				return nil, gerr
			}
			if authErr == nil && authRecord != nil {
				record = authRecord
				fromAuthStore = true
			}
		}
		if record == nil {
			return nil, errors.Unauthenticated("invalid refresh token")
		}
	}

	// 4b. SECURITY (RFC 6749 §1.5): the refresh token must belong to the
	// requesting client. Without this check, a token stolen from client A
	// can be refreshed using client B's credentials.
	if record.ClientID != uuid.Nil && record.ClientID != client.ID {
		return nil, errors.Unauthenticated("refresh token was issued to a different client")
	}

	// 4c. (#21) SECURITY: a revoked session must not mint new tokens. This
	// closes the Logout-vs-refresh TOCTOU (refresh landing after logout
	// previously minted a fresh access+refresh pair). Legacy rows without
	// session linkage (uuid.Nil) keep the previous behavior.
	if record.SessionID != uuid.Nil {
		var revokedAt *time.Time
		var err error
		if p := s.rlsPool(); p != nil {
			tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: req.TenantID})
			err = rls.WithTenantQueryRow(tctx, p, `SELECT revoked_at FROM sessions WHERE id = $1`, record.SessionID).Scan(&revokedAt)
		} else if s.pool != nil {
			// Test seam (line-699 pattern): fakes fall back to raw query.
			err = s.pool.QueryRow(ctx, `SELECT revoked_at FROM sessions WHERE id = $1`, record.SessionID).Scan(&revokedAt)
		}
		if err == nil && revokedAt != nil {
			slog.Warn("oauth: refresh rejected - session revoked", // (#26)
				"tenant_id", req.TenantID, "user_id", record.UserID, "session_id", record.SessionID)
			s.revokeFamily(ctx, req.TenantID, record.UserID, client.ID, record.FamilyID)
			s.killSessionOnTheft(ctx, req.TenantID, record.SessionID, "session revoked")
			return nil, errors.Unauthenticated("session has been revoked")
		} else if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
			// (#212 R83) sessions is a core table (001): an unreadable
			// revocation check must not hand a possibly-revoked session a
			// fresh 30-day token pair. Fail closed - the users lookup in
			// this same grant already fails closed on infra errors.
			slog.Error("oauth: session revocation check failed - refresh DENIED (fail closed)",
				"session_id", record.SessionID, "err", err)
			return nil, errors.Internal("session revocation check unavailable", err)
		}
	}

	// 5. Reuse detection (RFC 6749 §10.4): a used/revoked token presented
	// again means theft - mark the family and revoke ALL of its tokens.
	//
	// One exception, the refresh replay grace (acceptRefreshReplay): a
	// rotation consumed this token moments ago and this is the first time it
	// is presented again - what a client looks like whose rotation succeeded
	// here while its answer never reached it. That request goes on to a fresh
	// pair (step 7 skips the consume: the replay claimed the token instead).
	// Everything else is theft as before.
	var replay *acceptedReplay
	if record.Used || record.Revoked {
		accepted, aerr := s.acceptRefreshReplay(ctx, req.TenantID, record, tokenHash)
		if aerr != nil {
			return nil, aerr
		}
		if accepted != nil {
			replay = accepted
		} else {
			// A token that a rotation consumed carries its chain in the family
			// it roots at its own ID when its row has none (7a) - a row written
			// before families were tracked; every token issued today carries its
			// family from the start. That family is flagged and revoked like any
			// other, so a second presentation of the same spent token racing the
			// first is caught by the grant's post-insert guard. A token that never
			// rotated has no chain to act on: the ladder's user+client tier (R18)
			// stays its reach. used_at is what a rotation's consume alone writes.
			family := record.FamilyID
			if family == "" && record.UsedAt != nil && record.ID != uuid.Nil {
				family = record.ID.String()
			}
			slog.Warn("oauth: refresh token reuse detected - revoking family", // (#26) theft signal must be observable
				"tenant_id", req.TenantID, "user_id", record.UserID, "family_id", family)
			if family != "" && s.tokenFamilyStore != nil {
				_ = s.tokenFamilyStore.MarkTheft(ctx, family)
			}
			s.revokeFamily(ctx, req.TenantID, record.UserID, client.ID, family)
			s.killSessionOnTheft(ctx, req.TenantID, record.SessionID, "refresh token reuse")
			return nil, errors.Unauthenticated("refresh token reuse detected - all tokens revoked")
		}
	}

	// 6. Check expiry.
	if time.Now().After(record.ExpiresAt) {
		if err := s.tokenRepo.RevokeRefreshToken(ctx, req.TenantID, tokenHash); err != nil {
			slog.Warn("oauth: failed to revoke expired refresh token", "err", err)
		}
		return nil, errors.Unauthenticated("refresh token expired")
	}

	// 7. Token is valid - rotate it (mark old as used, issue new).

	// 6b. SECURITY: verify the user is still active. A soft-deleted, suspended,
	// or locked user must not be able to refresh tokens indefinitely.
	if s.pool != nil {
		var userStatus string
		err := s.pool.QueryRow(ctx,
			`SELECT status FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`,
			record.UserID, req.TenantID).Scan(&userStatus)
		if err != nil || userStatus != "active" {
			// Revoke the token since the user is no longer valid.
			if rerr := s.tokenRepo.RevokeRefreshToken(ctx, req.TenantID, tokenHash); rerr != nil {
				slog.Warn("oauth: failed to revoke refresh token of inactive user", "err", rerr)
			}
			return nil, errors.Unauthenticated("user account is not active")
		}
	}

	// 7. Atomically consume the old token (rotation). The conditional UPDATE
	// closes the check-then-use TOCTOU race: exactly one concurrent request
	// can consume the token; a loser means the token was already consumed -
	// i.e. reuse - and must trigger theft response.
	// Auth-store (Redis) tokens are not in the DB, so consume misses them;
	// skip reuse handling for that path (its old token lifecycle is owned by
	// the Auth service).
	// consumed: an accepted replay claimed the token at step 5 instead, so only
	// an ordinary rotation consumes it here.
	consumed := replay != nil
	if replay == nil {
		consumed, err = s.tokenRepo.ConsumeRefreshToken(ctx, req.TenantID, tokenHash)
		if err != nil {
			slog.Error("oauth: failed to consume (rotate) refresh token", "err", err)
			return nil, errors.Internal("token rotation failed", err)
		}
		if !consumed && !fromAuthStore {
			// The record was read before the other request's consume. Read it
			// again to learn whether that was a rotation: its used_at is set
			// then, and a row without a family keeps the chain at its own ID
			// (the same resolution as step 5 and 7a), so the winner's post-insert
			// guard sees the flag. A token that was revoked rather than consumed
			// has no chain: the ladder's user+client tier stays its reach.
			family := record.FamilyID
			if family == "" {
				if fresh, rerr := s.tokenRepo.GetRefreshToken(ctx, req.TenantID, tokenHash); rerr == nil && fresh != nil && fresh.UsedAt != nil && fresh.ID != uuid.Nil {
					family = fresh.ID.String()
				}
			}
			slog.Warn("oauth: refresh token consumed concurrently - treating as reuse",
				"tenant", req.TenantID, "family", family)
			if family != "" && s.tokenFamilyStore != nil {
				_ = s.tokenFamilyStore.MarkTheft(ctx, family)
			}
			s.revokeFamily(ctx, req.TenantID, record.UserID, client.ID, family)
			s.killSessionOnTheft(ctx, req.TenantID, record.SessionID, "concurrent refresh use")
			return nil, errors.Unauthenticated("refresh token reuse detected - all tokens revoked")
		}
	}

	// 7a. Resolve the rotation family: inherit from the consumed token, or
	// start a new family rooted at the consumed token's ID.
	familyID := record.FamilyID
	if familyID == "" {
		familyID = record.ID.String()
	}

	// 8. Issue new access token.
	// SECURITY: Filter client-requested scopes to standard OAuth scopes only.
	// Admin scopes (platform:*, tenant:*) come from the user's DB role keys,
	// not from the refresh request - prevents scope escalation.
	// RFC 6749 §6: requested scope must not include any scope not originally granted.
	requested := req.Scope
	// RFC 6749 §6: a request without a scope parameter is for the scope that
	// was originally granted. Read as "no scope" - what this did - the new
	// access token carried none, `openid` was gone so no ID token was issued
	// (§12), and the empty list was stored on the rotated token: a single
	// such refresh (the SDK sends no scope) and the grant never got its
	// scopes back.
	if len(requested) == 0 {
		requested = record.Scope
	}
	safeScopes := FilterSafeScopes(requested)
	// Narrow to scopes that were in the original authorization (record.Scope).
	if len(record.Scope) > 0 {
		recordScopeSet := make(map[string]bool, len(record.Scope))
		for _, sc := range record.Scope {
			recordScopeSet[sc] = true
		}
		narrowed := safeScopes[:0]
		for _, sc := range safeScopes {
			if recordScopeSet[sc] {
				narrowed = append(narrowed, sc)
			}
		}
		safeScopes = narrowed
	}
	// (R65) one fetchUserRolesAndKeys supplies BOTH the scope-string keys
	// and the roles claim names; the mint used to refetch the same join.
	roleNames, roleKeys, rkErr := s.fetchUserRolesAndKeys(ctx, req.TenantID, record.UserID)
	if rkErr != nil {
		// (#335 R147) fail-closed: refresh must not silently strip the
		// user's role-derived scopes on a DB error.
		return nil, errors.Internal("fetch user role keys", rkErr)
	}
	accessTokenScope := strings.TrimSpace(joinScopes(safeScopes) + " " + strings.Join(roleKeys, " "))
	accessToken, expiresIn, err := s.issueAccessTokenWithAMR(ctx, record.UserID, req.TenantID, resolveAudience(req.Audience, client.ClientID), accessTokenScope, nil, "", time.Time{}, nil, roleNames)
	if err != nil {
		return nil, err
	}

	// 8a. (#21) Persist the CURRENT access-token JTI to the session so that
	// Logout's JTI blocklist targets the live token. Before this, sessions.jti
	// held the login-time JTI forever - after any refresh the blocklist missed
	// the token the client actually holds. WHERE revoked_at IS NULL: a session
	// revoked concurrently with this refresh stays revoked (no zombie jti).
	if jti := jtiFromToken(accessToken); jti != "" && record.SessionID != uuid.Nil {
		var jtiErr error
		if p := s.rlsPool(); p != nil {
			tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: req.TenantID})
			_, jtiErr = rls.WithTenantExec(tctx, p, `UPDATE sessions SET jti = $2, token_exp = $3 WHERE id = $1 AND revoked_at IS NULL`,
				record.SessionID, jti, time.Now().Add(time.Duration(expiresIn)*time.Second))
		} else if s.pool != nil {
			// Test seam (line-699 pattern).
			_, jtiErr = s.pool.Exec(ctx, `UPDATE sessions SET jti = $2, token_exp = $3 WHERE id = $1 AND revoked_at IS NULL`,
				record.SessionID, jti, time.Now().Add(time.Duration(expiresIn)*time.Second))
		}
		if jtiErr != nil {
			// (#213 R83) this write is what lets Logout's JTI blocklist
			// target the token the client actually holds; skipping it on
			// failure leaves the fresh access token un-blocklistable for its
			// full TTL. Abort the grant: the old refresh token is already
			// consumed, so the user re-authenticates - the same accepted
			// stranding mode as a StoreRefreshToken failure below.
			slog.Error("oauth: session JTI update failed - aborting refresh grant (logout blocklist integrity)",
				"session_id", record.SessionID, "err", jtiErr)
			return nil, errors.Internal("session jti update failed", jtiErr)
		}
		s.trackSessionJTI(ctx, record.SessionID.String(), jti, time.Now().Add(time.Duration(expiresIn)*time.Second))
	}

	// 9. Issue new refresh token (rotation).
	newRefreshToken, err := pkgcrypto.GenerateRandomToken(32)
	if err != nil {
		return nil, errors.Internal("generate refresh token", err)
	}
	newRecord := &domain.RefreshTokenRecord{
		ID:        uuid.New(),
		TenantID:  req.TenantID,
		ClientID:  client.ID,
		UserID:    record.UserID,
		TokenHash: hashTokenSHA256(newRefreshToken),
		Scope:     safeScopes,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour), // 30 days
		FamilyID:  familyID,
		SessionID: record.SessionID, // (#21) rotation preserves session linkage
	}
	// SECURITY: if storing the new token fails we must not hand the client an
	// unusable refresh token - fail the request instead.
	if err := s.tokenRepo.StoreRefreshToken(ctx, newRecord); err != nil {
		slog.Error("oauth: failed to store rotated refresh token", "err", err)
		return nil, errors.Internal("store refresh token", err)
	}

	// 9a. Register the rotation in the family registry (best-effort).
	if s.tokenFamilyStore != nil {
		rotated := record.ID.String()
		if replay != nil {
			// A replay does not rotate the spent token a second time: the registry
			// reads a second rotation of one token as theft and would kill the pair
			// just issued. It continues the line of the successor that was lost.
			rotated = replay.lostSuccessor
		}
		if rotated != "" {
			_ = s.tokenFamilyStore.RegisterRotation(ctx, familyID, rotated, newRecord.ID.String())
		} else {
			slog.Warn("oauth: refresh replay - the family registry has no entry for the lost successor; rotation not registered",
				"tenant_id", req.TenantID, "family_id", familyID)
		}
	}

	// 9b. (#336 R147) post-insert family-liveness guard: the revocation
	// sweep (RevokeRefreshTokensByFamily) is a point-in-time UPDATE over
	// rows that EXIST - a family revoke (session logout or theft ladder)
	// racing this rotation between the consume at step 7 and the INSERT
	// above lands BEFORE the insert and cannot see N+1, leaving a zombie
	// live token in a revoked family for 30 days. Re-checking AFTER the
	// insert closes every interleaving: if the revoke already fired we
	// observe its effect (session revoked_at / registry theft flag) and
	// kill N+1 with a fresh sweep; if it fires later, the sweep itself now
	// sees N+1. Legacy rows with SessionID=uuid.Nil are covered by the
	// registry arm.
	{
		revokedPost := false
		if record.SessionID != uuid.Nil {
			var revokedAt *time.Time
			var serr error
			if p := s.rlsPool(); p != nil {
				tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: req.TenantID})
				serr = rls.WithTenantQueryRow(tctx, p, `SELECT revoked_at FROM sessions WHERE id = $1`, record.SessionID).Scan(&revokedAt)
			} else if s.pool != nil {
				serr = s.pool.QueryRow(ctx, `SELECT revoked_at FROM sessions WHERE id = $1`, record.SessionID).Scan(&revokedAt)
			}
			if serr == nil && revokedAt != nil {
				revokedPost = true
			}
		}
		if !revokedPost && s.tokenFamilyStore != nil && familyID != "" {
			if fam, gerr := s.tokenFamilyStore.GetFamily(ctx, familyID); gerr == nil {
				if td, _ := fam["theft_detected"].(bool); td {
					revokedPost = true
				}
			} else {
				// (sa-306) observable, not silent: a broken theft arm should
				// leave a diagnostic trail.
				slog.Warn("oauth: family registry lookup failed during post-insert guard",
					"family_id", familyID, "err", gerr)
			}
		}
		if revokedPost {
			slog.Warn("oauth: rotated token landed in a revoked/theft-flagged family - killing N+1",
				"tenant_id", req.TenantID, "user_id", record.UserID, "family_id", familyID)
			if fr, ok := s.tokenRepo.(FamilyRevoker); ok {
				if rerr := fr.RevokeRefreshTokensByFamily(ctx, req.TenantID, familyID); rerr != nil {
					slog.Error("oauth: post-insert family sweep failed - zombie N+1 may survive",
						"family_id", familyID, "err", rerr)
				}
			}
			return nil, errors.Unauthenticated("session has been revoked")
		}
	}

	// 9c. The refresh replay grace: a family holds one live refresh token,
	// and after a replay that is the pair just issued. A second one means a
	// rotation of the lost successor slipped in beside the replay - its
	// consume landed between the replay's claim and its sweep and its token
	// was stored after it. A split chain is theft: flag the family, take
	// both, and answer as the reuse response does.
	if replay != nil {
		live, lerr := s.liveTokensInFamily(ctx, req.TenantID, familyID)
		if lerr != nil {
			slog.Error("oauth: refresh replay - cannot tell whether the family holds a second live token, no pair issued",
				"tenant_id", req.TenantID, "family_id", familyID, "err", lerr)
			_ = s.tokenRepo.(FamilyRevoker).RevokeRefreshTokensByFamily(ctx, req.TenantID, familyID)
			return nil, errors.Internal("refresh replay handling failed", lerr)
		}
		if live != 1 {
			slog.Warn("oauth: refresh replay - the family holds more than one live token, answering as theft",
				"tenant_id", req.TenantID, "user_id", record.UserID, "family_id", familyID, "live", live)
			if s.tokenFamilyStore != nil {
				_ = s.tokenFamilyStore.MarkTheft(ctx, familyID)
			}
			s.revokeFamily(ctx, req.TenantID, record.UserID, client.ID, familyID)
			s.killSessionOnTheft(ctx, req.TenantID, record.SessionID, "refresh replay split the chain")
			return nil, errors.Unauthenticated("refresh token reuse detected - all tokens revoked")
		}
	}

	resp := &TokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
		RefreshToken: newRefreshToken,
		Scope:        accessTokenScope,
	}

	// OIDC Core §12: issue a fresh id_token on refresh when openid scope present.
	if contains(safeScopes, "openid") {
		accessTokenHash := sha256.Sum256([]byte(accessToken))
		atHash := base64.RawURLEncoding.EncodeToString(accessTokenHash[:16])
		idToken, err := s.issueIDToken(record.UserID, req.TenantID, client.ClientID, "", &IDTokenOptions{
			AtHash: atHash,
		})
		if err == nil {
			resp.IDToken = idToken
		}
	}

	return resp, nil
}

// lookupAuthRefreshToken checks the Auth service's Redis store for a refresh
// token issued by /api/v1/auth/login. The Auth service stores tokens with key
// "ggid:rt:{sha256_hex}" and value = token ID (UUID). We read the token ID,
// then construct a RefreshTokenRecord so the caller can issue new tokens.
func (s *OAuthService) lookupAuthRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash, plaintext string, requestingClientID uuid.UUID) (*domain.RefreshTokenRecord, error) {
	redisKey := "ggid:rt:" + tokenHash
	// SECURITY: Use GetDel for one-time use semantics - prevents indefinite token reuse.
	tokenIDStr, err := s.rdb.GetDel(ctx, redisKey)
	if err != nil || tokenIDStr == "" {
		return nil, fmt.Errorf("refresh token not found in auth redis")
	}

	tokenID, err := uuid.Parse(tokenIDStr)
	if err != nil {
		return nil, fmt.Errorf("invalid token ID in redis: %s", tokenIDStr)
	}

	// SECURITY (R24 P1): Restore UserID from the Auth service's refresh_tokens
	// table. Without this, record.UserID = uuid.Nil → production user-status
	// check fails (token rotation broken) / dev issues nil-subject tokens.
	// (#21) session_id is also restored: auth tokens carry it (auth repo
	// INSERT includes session_id) and the refresh flow needs it for the
	// revoked-session gate + live-JTI persistence.
	var userID, userTenantID, sessionID uuid.UUID
	if s.pool != nil {
		// (#28) refresh_tokens is RLS-FORCED (migration 047) - a raw query on
		// s.pool runs with an empty app.tenant_id and silently matches zero
		// rows under enforced RLS, bricking console-token refresh AND
		// destroying the client's token (the GetDel above already consumed
		// the Redis entry). Same tenant-in-ctx routing as #24.
		if p := s.rlsPool(); p != nil {
			tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tenantID})
			err = rls.WithTenantQueryRow(tctx, p,
				`SELECT user_id, tenant_id, COALESCE(session_id, '00000000-0000-0000-0000-000000000000') FROM refresh_tokens WHERE id = $1`,
				tokenID).Scan(&userID, &userTenantID, &sessionID)
		} else {
			err = s.pool.QueryRow(ctx,
				`SELECT user_id, tenant_id, COALESCE(session_id, '00000000-0000-0000-0000-000000000000') FROM refresh_tokens WHERE id = $1`,
				tokenID).Scan(&userID, &userTenantID, &sessionID)
		}
		if err != nil {
			if stderrors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("refresh token not found in auth store")
			}
			// (#31) Infra failure (connection refused, rls begin-tx error,
			// timeout) must NOT masquerade as invalid_grant: the GetDel above
			// already consumed the one-time Redis entry, so this error class
			// bricks the token through no fault of the client - surface it as
			// a 500-class server_error (errors.Internal renders the
			// 'internal:' keyword the token endpoint maps to 500) instead of
			// a 400 the client will read as "token invalid".
			slog.Warn("oauth: auth-store refresh lookup failed after GetDel consumed the redis entry", "error", err)
			return nil, errors.Internal(fmt.Sprintf("auth store lookup failed: %v", err), err)
		}
		// SECURITY: Verify the token belongs to the requesting tenant.
		if userTenantID != tenantID {
			return nil, fmt.Errorf("refresh token tenant mismatch")
		}
	} else {
		// dev/test: no DB, cannot verify user - fail-closed.
		return nil, fmt.Errorf("auth store unavailable")
	}

	// SECURITY (P2-56): Bind the token to the requesting client so the
	// caller's client_id binding check (L1654) applies. Auth-issued tokens
	// are first-party (gcid-console), so binding to the requesting client
	// is correct - only the client that received the token can refresh it.
	return &domain.RefreshTokenRecord{
		ID:        tokenID,
		TenantID:  tenantID,
		UserID:    userID,
		ClientID:  requestingClientID,
		TokenHash: tokenHash,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour), // Auth tokens expire in 30 days
		SessionID: sessionID,
	}, nil
}

// jtiFromToken (#21) extracts the jti claim from a token we JUST minted
// in-process. ParseUnverified is safe here: the input is our own signed
// output, never attacker-controlled.
func jtiFromToken(token string) string {
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		return ""
	}
	jti, _ := claims["jti"].(string)
	return jti
}

// --- Client Credentials Grant ---

// ClientCredentialsRequest holds parameters for the client_credentials grant.
type ClientCredentialsRequest struct {
	TenantID     uuid.UUID
	ClientID     string
	ClientSecret string
	Scope        []string
	Audience     string // optional target audience (defaults to client_id)
}

// ClientCredentials issues tokens for machine-to-machine authentication.
