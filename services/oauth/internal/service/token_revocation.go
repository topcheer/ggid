package service

// Token revocation methods for OAuthService.
// Extracted from oauth_service.go.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"log/slog"
	"strconv"

	ggidauth "github.com/ggid/ggid/pkg/auth"
)

// cascadeRevokeSessionAccessTokens blocklists every access-token JTI minted
// under the session that owns the revoked refresh token (S2-B3). Without this
// an RFC 7009 /revoke of a refresh token left the already-issued access
// tokens valid until exp. Session-scoped, i.e. the RFC 7009 §2.1 "MAY revoke
// related tokens" branch taken fail-closed: a successor AT minted by a later
// refresh of the same session is covered too. Sibling refresh tokens are NOT
// touched — only the presented token is revoked. Best-effort: the
// refresh-token revoke itself already succeeded when this is called.
func (s *OAuthService) cascadeRevokeSessionAccessTokens(tokenHash string) {
	// The registry lives behind the raw go-redis client (SetJTIRegistry), NOT
	// the service-subset RedisCmdable (s.rdb) whose Del/ZAdd signatures differ.
	if s.tokenRepo == nil || s.jtiStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Nil tenant: lookup by token hash alone (same convention as
	// RevokeRefreshToken; the hash is a SHA-256 of a high-entropy token).
	rec, err := s.tokenRepo.GetRefreshToken(ctx, uuid.Nil, tokenHash)
	if err != nil || rec == nil || rec.SessionID == uuid.Nil {
		return
	}
	if n, err := ggidauth.RevokeSessionJTIs(ctx, s.jtiStore, rec.SessionID.String()); err != nil {
		slog.Warn("oauth: session access-token cascade revoke failed", "session_id", rec.SessionID, "blocklisted", n, "err", err)
	}
}

func (s *OAuthService) RevokeToken(tokenStr string, tokenTypeHint ...string) error {
	if tokenStr == "" {
		return nil // RFC 7009: return 200 even for empty token
	}

	// (#302 R123) keep the introspection cache honest: a revoked token must
	// not surface active from a cached entry for up to the active TTL.
	// (#304 R124) DOUBLE invalidation: a single pre-store delete races a
	// concurrent miss-path introspection that read the store pre-commit and
	// re-pins an ACTIVE entry AFTER this delete (the hit path never
	// re-consults the store). Deleting again after the writes close the
	// lost-invalidation window to the sub-ms store-write interval; a
	// per-token epoch counter is the fully-correct future hardening.
	if s.introspectionCache != nil {
		s.introspectionCache.InvalidateCache(tokenStr)
	}
	defer func() {
		if s.introspectionCache != nil {
			s.introspectionCache.InvalidateCache(tokenStr)
		}
	}()

	// Store the token hash in the revocation list.
	tokenHash := hashTokenSHA256(tokenStr)

	// (#770 R500 sa-107) durable-tier tracker: an in-memory-only revocation
	// is a same-pod illusion in multi-instance deployments (other pods'
	// IsTokenRevoked never sees the sync.Map). When at least one durable
	// tier (Redis or a DB write) is CONFIGURED yet every one of them
	// failed, return an error so the /revoke handler can answer 503
	// instead of a false 200.
	durableOK := false
	// JWT path durable tiers (Redis blacklist + sessions/cascade writes).
	jwtDurableConfigured := s.rdb != nil || s.pool != nil

	// Handle refresh token revocation: if the hint says refresh_token, or
	// if the token doesn't parse as a JWT, try revoking it as a refresh
	// token in the DB before falling back to the JWT blacklist path.
	hintIsRefresh := len(tokenTypeHint) > 0 && tokenTypeHint[0] == "refresh_token"
	if hintIsRefresh || !strings.Contains(tokenStr, ".") {
		// Try to revoke as a refresh token in the DB.
		if s.tokenRepo != nil {
			// Nil tenant: revocation matches by token hash alone (hash is a
			// SHA-256 of a high-entropy token, so this is safe).
			// (#873 R70) bounded ctx (R67 pattern): an unbounded Background let
			// a hung DB stall the RFC7009 revocation path.
			rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := s.tokenRepo.RevokeRefreshToken(rctx, uuid.Nil, tokenHash); err != nil {
				slog.Warn("oauth: failed to revoke refresh token in DB", "err", err)
			} else {
				durableOK = true
				// S2-B3: a revoked RT must not leave its session's
				// already-issued access tokens usable until exp.
				s.cascadeRevokeSessionAccessTokens(tokenHash)
			}
			rcancel()
		}
		// Also blacklist the hash in Redis (covers cross-instance checks).
		if s.rdb != nil {
			// SECURITY: Use TTL to prevent unbounded Redis memory growth from
			// invalid token revocation attempts. 24h is sufficient for propagation.
			if err := s.rdb.Set(context.Background(), "oauth:revoked:"+tokenHash, "0", 24*time.Hour); err != nil {
				slog.Warn("oauth: failed to blacklist revoked token hash in redis", "err", err)
			} else {
				durableOK = true
			}
			// SECURITY: Also delete Auth service refresh token key (ggid:rt:)
			// to revoke tokens issued by /api/v1/auth/login via the OAuth endpoint.
			s.rdb.Del(context.Background(), "ggid:rt:"+tokenHash)
		}
		// SECURITY: Also revoke in the Auth service's refresh_tokens table
		// (separate from oauth's oidc_refresh_tokens).
		// (#29 Option-B, R16) refresh_tokens is RLS-FORCED (047) and /revoke
		// carries no tenant context, so a raw UPDATE matches zero rows under
		// enforced RLS (and historically ALSO referenced a nonexistent
		// "revoked" boolean column - the error was swallowed below, so the
		// mirror never worked). Route through the tenant-blind SECURITY
		// DEFINER function created by migration 058; fall back to a
		// corrected raw UPDATE (revoked_at form) on pre-058 environments.
		if s.pool != nil {
			// (#29 Option-B honesty, R44) The fn returns the revoked-row count.
			// Claim durable success ONLY when a row was actually revoked: the
			// pre-058 raw fallback runs with an empty app.tenant_id and
			// RLS-FORCED refresh_tokens (047) silently match zero rows - a
			// no-error no-match UPDATE must not report the revocation as done.
			var revoked int
			if err := s.pool.QueryRow(context.Background(),
				`SELECT revoke_auth_refresh_by_hash($1)`, tokenHash).Scan(&revoked); err == nil {
				if revoked > 0 {
					durableOK = true
				} else {
					slog.Info("oauth: auth refresh mirror revoked 0 rows (already revoked or unknown token)")
				}
			} else {
				ct, uerr := s.pool.Exec(context.Background(),
					`UPDATE refresh_tokens SET revoked_at = NOW() WHERE token_hash = $1 AND revoked_at IS NULL`,
					tokenHash)
				switch {
				case uerr != nil:
					slog.Warn("oauth: failed to revoke auth refresh token in DB", "err", uerr)
				case ct.RowsAffected() > 0:
					durableOK = true
				default:
					// No error but no rows: already revoked, unknown token, or
					// (pre-058 + enforced RLS) the tenant-blind fallback was
					// filtered out. Do not claim durable success.
					slog.Info("oauth: auth refresh fallback matched 0 rows (already revoked, unknown token, or enforced RLS on pre-058)")
				}
			}
		}
		if durableOK {
			return nil
		}
		// Refresh path durable tiers (tokenRepo + Redis + auth DB mirror).
		if s.rdb != nil || s.pool != nil || s.tokenRepo != nil {
			return fmt.Errorf("oauth: refresh-token revocation failed on every durable tier")
		}
		return nil
	}

	// Parse the token to get its claims (don't fail on invalid tokens).
	claims, err := s.ParseAccessToken(tokenStr)
	if err != nil {
		// RFC 7009: invalid token → still return 200, but store hash
		// so IsTokenRevoked can report it as revoked.
		// Try Redis first (for HA/multi-instance).
		if s.rdb != nil {
			// SECURITY: TTL prevents unbounded growth from repeated invalid revokes.
			if e := s.rdb.Set(context.Background(), "oauth:revoked:"+tokenHash, "0", 24*time.Hour); e == nil {
				return nil
			}
			// (#770 R500) Redis failed on an UNPARSEABLE token: the token
			// cannot pass JWT validation anywhere, so the revocation is
			// advisory only - keep RFC 7009's 200 (no probe signal).
		}
		// (#944 R53) mirror the Redis leg's 24h TTL: the local fallback used
		// to store int64(0), which the sweeper's `expUnix > 0` branch
		// explicitly skips - unparseable-token revocations accumulated
		// forever in no-Redis deployments and during Redis outages (exactly
		// when logout/retry traffic floods in), with no cap on revokedTokens.
		// A real expiry keeps IsTokenRevoked's presence check intact for 24h
		// (an unparseable token can never validate anywhere anyway - #770
		// R500 advisory semantics) and then ages out via the existing
		// sweeper int64 branch.
		revokedTokens.Store(tokenHash, unparseableRevokeExpiry())
		return nil
	}

	exp := getInt64Claim(claims, "exp")
	// Calculate TTL: revoke until token expiry (no point keeping it longer).
	var ttl time.Duration
	if exp > 0 {
		ttl = time.Until(time.Unix(exp, 0))
		if ttl <= 0 {
			ttl = 0 // already expired, no TTL needed
		}
	}
	// SECURITY: Cascade — revoke refresh tokens for this user AND client only,
	// not ALL the user's refresh tokens across all clients/sessions.
	// Revoking one stolen token should not DoS the victim's other sessions.
	if s.pool != nil {
		tenantIDStr := getStringClaim(claims, "tenant_id")
		subStr := getStringClaim(claims, "sub")
		clientID := getStringClaim(claims, "aud") // audience = client_id string ("gcid_...")
		if tenantIDStr != "" && subStr != "" {
			tenantID, _ := uuid.Parse(tenantIDStr)
			userID, _ := uuid.Parse(subStr)
			if tenantID != uuid.Nil && userID != uuid.Nil {
				ctx := context.Background()
				// (#sdk/swift) oidc_refresh_tokens.client_id is the client ROW's
				// UUID, while the access token's `aud` carries the public
				// client_id string. Binding $3 to that string made every cascade
				// UPDATE fail ("invalid input syntax for type uuid"): the error
				// was swallowed below as a Warn, so revoking an access token never
				// revoked its sibling refresh tokens (verified live - refresh still
				// succeeded after logout). Resolve the string to the row first; an
				// `aud` that is not one of this tenant's clients (custom resource
				// audience) falls back to the tenant+user scope, as before.
				clientUUID := s.resolveClientUUID(tenantID, clientID)
				if clientID != "" && clientUUID != uuid.Nil {
					// (#180 R71) the discarded cascade errors left sibling refresh
					// tokens usable at /token after an access-token revocation,
					// with no operator signal (handler 200 is RFC 7009-correct).
					if _, err := s.pool.Exec(ctx,
						`UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND user_id = $2 AND client_id = $3 AND revoked = false`,
						tenantID, userID, clientUUID); err != nil {
						slog.Warn("oauth: refresh-token cascade revoke (client-scoped) failed", "err", err)
					} else {
						durableOK = true
					}
				} else if clientID != "" {
					slog.Warn("oauth: refresh-token cascade: audience is not a client of this tenant, skipping client-scoped revoke", "aud", clientID, "tenant_id", tenantID)
				} else {
					if _, err := s.pool.Exec(ctx,
						`UPDATE oidc_refresh_tokens SET revoked = true WHERE tenant_id = $1 AND user_id = $2 AND revoked = false`,
						tenantID, userID); err != nil {
						slog.Warn("oauth: refresh-token cascade revoke (all clients) failed", "err", err)
					} else {
						durableOK = true
					}
				}
			}
		}
	}

	// (#42 R19) DB-backed sessions revoke runs REGARDLESS of the Redis
	// outcome. It previously sat inside the rdb.Set-success branch below:
	// when Set failed (Redis blip at revoke time) the sessions row was
	// never marked revoked and the only record was the in-memory store,
	// which IsTokenRevoked's tier-1 'neg' marker then masked indefinitely
	// via a 15s re-arm cycle (each marker expiry, any pod's DB tier found
	// the unrevoked row and re-wrote 'neg'). Hoisting lets the
	// authoritative tier converge: after a Redis blip the next DB check
	// finds revoked_at set and caches "1" instead.
	// (#29 R16) sessions is RLS-FORCED (036): a raw tenant-less UPDATE
	// silently no-ops under enforced RLS. The access token's own claims
	// carry the tenant - no chicken-and-egg.
	if jti := getStringClaim(claims, "jti"); jti != "" && exp > 0 && s.pool != nil {
		sessStmt := `UPDATE sessions SET revoked_at = NOW() WHERE jti = $1 AND revoked_at IS NULL`
		// (#704 R71) the session-revoke UPDATE is the same swallow pattern
		// #180 fixed for the refresh-token cascade three lines above: on
		// failure the Redis Set + in-memory store below still let
		// RevokeToken return nil, but the authoritative tier
		// (sessions.revoked_at, read by IsTokenRevoked's DB tier and the
		// session-management face) never converges - the revocation is lost
		// after a Redis failover/restart. Warn, don't fail (multi-tier
		// design, #42 hoist).
		if p := s.rlsPool(); p != nil {
			if tid, perr := uuid.Parse(getStringClaim(claims, "tenant_id")); perr == nil && tid != uuid.Nil {
				tctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tid})
				if _, err := rls.WithTenantExec(tctx, p, sessStmt, jti); err != nil {
					slog.Warn("oauth: session revoke (tenant-scoped) failed", "err", err)
				} else {
					durableOK = true
				}
			} else {
				if _, err := s.pool.Exec(context.Background(), sessStmt, jti); err != nil {
					slog.Warn("oauth: session revoke (tenant-less fallback) failed", "err", err)
				} else {
					durableOK = true
				}
			}
		} else {
			if _, err := s.pool.Exec(context.Background(), sessStmt, jti); err != nil {
				slog.Warn("oauth: session revoke failed", "err", err)
			} else {
				durableOK = true
			}
		}
	}

	// Try Redis next (for HA/multi-instance propagation).
	if s.rdb != nil {
		if e := s.rdb.Set(context.Background(), "oauth:revoked:"+tokenHash, strconv.FormatInt(exp, 10), ttl); e == nil {
			durableOK = true
			// Also add JTI to the Gateway CAE blocklist ZSET so the gateway
			// can reject revoked tokens on every request (continuous access evaluation).
			if jti := getStringClaim(claims, "jti"); jti != "" && exp > 0 {
				s.rdb.ZAdd(context.Background(), "ggid:revoked_jti", float64(exp), jti)
			}
			return nil
		}
		// Set failed: fall through to the in-memory fallback below. The
		// sessions UPDATE above already ran, so the DB tier converges to
		// "1" once Redis recovers - the fallback is a same-pod stopgap.
	}
	revokedTokens.Store(tokenHash, exp)

	// (#770 R500 sa-107) every configured durable tier failed: the
	// sync.Map entry above only covers THIS pod. Report the failure so
	// /revoke answers 503 instead of a cross-instance false 200.
	if jwtDurableConfigured && !durableOK {
		return fmt.Errorf("oauth: token revocation failed on every durable tier")
	}
	return nil
}

// IsTokenRevoked checks if a token has been revoked.
// Priority: Redis (fast cache) → DB (authoritative) → fail-safe deny.
// The old sync.Map fallback is removed — it was unsafe across pod restarts
// (revoked tokens would survive restart) and multi-instance deployments.
func (s *OAuthService) IsTokenRevoked(tokenStr string) bool {
	tokenHash := hashTokenSHA256(tokenStr)
	cacheKey := "oauth:revoked:" + tokenHash

	// 1. Redis cache (fast path). Value "neg" is a short-TTL negative
	// marker written by the DB tier (R18): within its window the answer is
	// "not revoked" without a JWT parse + DB roundtrip per introspection.
	// Any positive write (RevokeToken) overwrites the marker immediately,
	// so revocation latency is bounded by the negative TTL (15s), not lost.
	if s.rdb != nil {
		if val, err := s.rdb.Get(context.Background(), cacheKey); err == nil {
			return val != "neg"
		}
	}

	// 2. In-memory cache (best-effort, for single-instance dev/test).
	if _, ok := revokedTokens.Load(tokenHash); ok {
		return true
	}

	// 3. DB check (authoritative — survives restarts, consistent across instances).
	// Parse the token to get its jti for a DB lookup.
	claims, err := s.ParseAccessToken(tokenStr)
	if err != nil {
		// Unparseable token — can't check DB, assume not revoked (the token
		// is invalid anyway and will be rejected by JWT validation).
		return false
	}
	jti, _ := claims["jti"].(string)
	if jti == "" || s.pool == nil {
		return false // no jti or no DB → can't check
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var revoked bool
	// (#29 R16) sessions is RLS-FORCED (036): the raw tenant-less lookup
	// below matched zero rows under enforced RLS, making this authoritative
	// tier silently fail-open on every Redis miss. The parsed access-token
	// claims carry the tenant - scope the query through pkg/rls when both
	// are available; keep the raw form for legacy pools/tests.
	stmt := `SELECT EXISTS(SELECT 1 FROM sessions WHERE jti = $1 AND revoked_at IS NOT NULL)`
	if p := s.rlsPool(); p != nil {
		if tid, perr := uuid.Parse(getStringClaim(claims, "tenant_id")); perr == nil && tid != uuid.Nil {
			tctx := tenant.WithContext(ctx, &tenant.Context{TenantID: tid})
			err = rls.WithTenantQueryRow(tctx, p, stmt, jti).Scan(&revoked)
		} else {
			err = s.pool.QueryRow(ctx, stmt, jti).Scan(&revoked)
		}
	} else {
		err = s.pool.QueryRow(ctx, stmt, jti).Scan(&revoked)
	}
	if err == nil && revoked {
		// Cache in Redis for future lookups.
		if s.rdb != nil {
			exp := getInt64Claim(claims, "exp")
			ttl := time.Duration(0)
			if exp > 0 {
				ttl = time.Until(time.Unix(exp, 0))
			}
			s.rdb.Set(context.Background(), cacheKey, "1", ttl)
		}
		revokedTokens.Store(tokenHash, getInt64Claim(claims, "exp"))
		return true
	}
	// (#216 R86) SELECT EXISTS always returns exactly one row, so err != nil
	// here is ALWAYS an infrastructure error (no ErrNoRows ambiguity) - the
	// old fall-through returned false, violating the "fail-safe deny" ladder
	// above and letting a revoked token introspect active:true / serve
	// /userinfo claims during DB blips (the R83 #212 sibling that was missed).
	// Fail closed: deny until the authoritative tier is readable again.
	if err != nil {
		slog.Error("oauth: revocation DB tier unavailable - fail-safe deny",
			"jti", jti, "err", err)
		return true
	}
	// (R18) Negative result: cache a short-TTL "neg" marker so the hot
	// introspection path skips the JWT parse + DB EXISTS for the next 15s.
	// Positive revocation overwrites the same key immediately.
	if s.rdb != nil {
		// (#46 R20) SetNX, not Set: a plain Set could clobber a positive
		// marker written by a RevokeToken that committed between this
		// request's DB read and this write (lost update -> revoked token
		// reads as valid for up to the neg TTL). SetNX never overwrites;
		// positive writers keep using plain Set and still overwrite a
		// standing neg immediately.
		_, _ = s.rdb.SetNX(context.Background(), cacheKey, "neg", 15*time.Second)
	}

	return false
}

// unparseableRevokeExpiry (#944 R53) is the local-fallback TTL for
// unparseable-token revocations - it mirrors the Redis leg's 24h TTL. The
// value MUST be > 0 so the sweeper's int64 branch (expUnix > 0) ages it out.
func unparseableRevokeExpiry() int64 {
	return time.Now().Add(24 * time.Hour).Unix()
}

func hashTokenSHA256(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// IsRefreshTokenLive reports whether an opaque refresh-token string is
// currently live. Two tiers, because refresh tokens come from two stores:
//
//   - the tenant-less Redis index ("ggid:rt:<sha256>") written by the auth
//     service's refresh path - a pure read, never consumes the entry (no
//     GetDel), so it is safe as an authentication probe;
//   - the OAuth token store (oidc_refresh_tokens) - every token minted by the
//     password / authorization-code / device grants. The refresh grant reads
//     that store FIRST, so a probe that only consulted Redis rejected each of
//     them (see the sdk/swift note below).
//
// JWT-shaped strings are refused here: they are access tokens, whose liveness
// is IntrospectToken's job.
//
// Pentest 2026-12-01 (S2 follow-up): the public-client /oauth/revoke gate
// only ran IntrospectToken, which is JWT-only, so a valid refresh token was
// never accepted as proof of possession -> 401 invalid_client -> the refresh
// token survived logout.
//
// sdk/swift (2026-12-08): the Redis-only probe still rejected OAuth-issued
// (DB-stored) refresh tokens - on the live deployment a native public client
// posting its refresh token to /oauth/revoke got 401 invalid_client and the
// token stayed live for its full 30-day lifetime. Hash-only lookup (nil
// tenant), the same key RevokeRefreshToken uses; unknown, used, revoked or
// expired records are not live, so nothing becomes an oracle.
func (s *OAuthService) IsRefreshTokenLive(tokenStr string) bool {
	if s == nil || tokenStr == "" || strings.Contains(tokenStr, ".") {
		return false
	}
	hash := hashTokenSHA256(tokenStr)
	if s.rdb != nil {
		if v, err := s.rdb.Get(context.Background(), "ggid:rt:"+hash); err == nil && v != "" {
			return true
		}
	}
	return s.storedRefreshTokenIsLive(hash)
}

// storedRefreshTokenIsLive is the token-store tier of IsRefreshTokenLive.
func (s *OAuthService) storedRefreshTokenIsLive(tokenHash string) bool {
	if s == nil || s.tokenRepo == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec, err := s.tokenRepo.GetRefreshToken(ctx, uuid.Nil, tokenHash)
	if err != nil || rec == nil {
		return false
	}
	return !rec.Used && !rec.Revoked && time.Now().Before(rec.ExpiresAt)
}

// resolveClientUUID maps a public client_id string ("gcid_...") to the client
// row's UUID for a tenant. uuid.Nil when the client is unknown to the tenant
// or no client registry is configured. A client_id that is itself a UUID is
// returned as-is (legacy rows where the string and the id coincide).
func (s *OAuthService) resolveClientUUID(tenantID uuid.UUID, clientID string) uuid.UUID {
	if s == nil || clientID == "" {
		return uuid.Nil
	}
	if id, err := uuid.Parse(clientID); err == nil {
		return id
	}
	if s.clientRepo == nil {
		return uuid.Nil
	}
	ctx, cancel := context.WithTimeout(tenant.WithContext(context.Background(), &tenant.Context{
		TenantID:       tenantID,
		IsolationLevel: tenant.IsolationShared,
	}), 5*time.Second)
	defer cancel()
	client, err := s.GetClient(ctx, clientID)
	if err != nil || client == nil {
		return uuid.Nil
	}
	return client.ID
}

// maskUser redacts a username for safe logging (PII protection).
// e.g. "alice.admin" → "al***", "a" → "***"
func maskUser(username string) string {
	if len(username) <= 2 {
		return "***"
	}
	return username[:2] + "***"
}
