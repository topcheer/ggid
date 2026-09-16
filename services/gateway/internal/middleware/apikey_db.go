package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBAPIKeyValidator validates API keys against the api_keys database table.
// Keys are stored as Argon2id hashes. The key format embeds a UUID for O(1)
// lookup: ggid_sk_<uuid>_<random_secret>. The validator extracts the UUID,
// fetches the stored hash, and verifies the full secret via Argon2id.
//
// Verified keys are cached for 5s keyed by SHA-256 of the full key (not
// the key ID); a janitor evicts expired entries (#265 R108). Negative
// results are not cached.
type DBAPIKeyValidator struct {
	pool  *pgxpool.Pool
	cache sync.Map // keyID string → *cachedKey
	ttl   time.Duration
	// (#786 V4 R32) janitor exit path + pool release, previously missing.
	janitorCtx    context.Context
	cancelJanitor context.CancelFunc
	closeOnce     sync.Once
}

type cachedKey struct {
	keyID    string // UUID extracted from the full key, for invalidation
	tenantID string
	scopes   []string
	status   string
	cachedAt time.Time
}

// NewDBAPIKeyValidator creates a DB-backed API key validator.
// Returns nil if dbURL is empty (API key auth disabled).
func NewDBAPIKeyValidator(ctx context.Context, dbURL string) *DBAPIKeyValidator {
	if dbURL == "" {
		return nil
	}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		// (#488 R277) a pool-creation failure (bad DSN, DB unreachable at
		// boot) previously returned nil exactly like config-off: an entire
		// auth mechanism silently disabled, indistinguishable from
		// intentional configuration. Still return nil (boot continues
		// without DB-backed keys) but LOUDLY - the operator must see it.
		slog.Error("api key validator: pool creation failed - DB-backed API key auth DISABLED",
			"error", err)
		return nil
	}
	v := &DBAPIKeyValidator{
		pool: pool,
		ttl:  5 * time.Second,
	}
	// (#786 V4 R32) the janitor had no exit path and the pool no Close -
	// the ctx param was used only for pgxpool.New and then dropped. Derive
	// a cancellable child so Close can stop both.
	janitorCtx, cancelJanitor := context.WithCancel(ctx)
	v.janitorCtx = janitorCtx
	v.cancelJanitor = cancelJanitor
	// (#265 R108) eviction janitor: the TTL was only checked on Load, so
	// expired entries (and, before this fix, attacker-planted negative
	// entries) were never removed - the map grew without bound and
	// Invalidate/InvalidateAll degraded to O(map).
	go v.janitor()
	return v
}

// janitor evicts expired cache entries. Only positive (verified-key)
// entries are cached now; their number is bounded by live API keys, but
// expired entries still need reclaiming so revocations do not leak memory.
func (v *DBAPIKeyValidator) janitor() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			now := time.Now()
			v.cache.Range(func(k, val any) bool {
				if ck, ok := val.(*cachedKey); ok && now.Sub(ck.cachedAt) >= v.ttl {
					v.cache.Delete(k)
				}
				return true
			})
		case <-v.janitorCtx.Done():
			return
		}
	}
}

// Close stops the janitor goroutine and releases the connection pool.
// (#786 V4 R32) previously neither existed: graceful shutdown leaked the
// pool and relied on process exit for the goroutine.
func (v *DBAPIKeyValidator) Close() {
	v.closeOnce.Do(func() {
		v.cancelJanitor()
		v.pool.Close()
	})
}

// Validate implements APIKeyValidator. It extracts the key ID from the
// plaintext key, looks up the stored Argon2id hash, and verifies the secret.
func (v *DBAPIKeyValidator) Validate(ctx context.Context, key string) (string, string, []string, error) {
	// Guard against nil pool — should never happen (NewDBAPIKeyValidator returns
	// nil if dbURL is empty), but defend against direct struct construction.
	if v.pool == nil {
		return "", "", nil, fmt.Errorf("api key validator not configured")
	}

	// Parse key format: ggid_sk_<uuid>_<random_secret>
	keyID, ok := parseAPIKeyID(key)
	if !ok {
		return "", "", nil, fmt.Errorf("invalid api key format")
	}

	// Check cache first — cache stores SHA-256 of the FULL key, not just keyID.
	// SECURITY: This prevents bypass where only UUID was cached and secret wasn't verified.
	keyHash := sha256Hex(key)
	if cached, ok := v.cache.Load(keyHash); ok {
		ck := cached.(*cachedKey)
		if time.Since(ck.cachedAt) < v.ttl {
			if ck.status != "active" {
				return "", "", nil, fmt.Errorf("api key is %s", ck.status)
			}
			return ck.tenantID, "", ck.scopes, nil
		}
	}

	// Query DB for the stored hash + metadata
	var tenantID, storedHash, status string
	var scopes []string
	var expiresAt time.Time

	err := v.pool.QueryRow(ctx, `
		SELECT tenant_id::text, key_hash, scopes, status, COALESCE(expires_at, 'epoch')
		FROM api_keys
		WHERE id = $1`,
		keyID,
	).Scan(&tenantID, &storedHash, &scopes, &status, &expiresAt)

	if stderrors.Is(err, pgx.ErrNoRows) {
		// (#265 R108) no negative caching: the lookup key is attacker-
		// controlled (any self-chosen UUID passes parseAPIKeyID), so every
		// unique bogus key used to insert a PERMANENT entry into a map with
		// no eviction - unauthenticated unbounded memory growth. The DB miss
		// is a cheap PK-indexed SELECT with no Argon2id cost, so nothing of
		// value is lost by re-querying.
		return "", "", nil, fmt.Errorf("invalid api key")
	}
	if err != nil {
		return "", "", nil, fmt.Errorf("api key lookup failed: %w", err)
	}

	if status != "active" {
		return "", "", nil, fmt.Errorf("api key is %s", status)
	}
	if !expiresAt.IsZero() && expiresAt.Year() > 1970 && time.Now().After(expiresAt) {
		return "", "", nil, fmt.Errorf("api key expired")
	}

	// Verify the full secret against the stored Argon2id hash.
	match, err := ggidcrypto.VerifyPassword(key, storedHash)
	if err != nil || !match {
		return "", "", nil, fmt.Errorf("invalid api key")
	}

	// Cache the result (key verified)
	v.cache.Store(keyHash, &cachedKey{
		keyID:    keyID,
		tenantID: tenantID,
		scopes:   scopes,
		status:   status,
		cachedAt: time.Now(),
	})

	// Async: update last_used_at (best-effort)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("apikey last_used_at update panic", "key_id", keyID, "error", r)
			}
		}()
		// (#521 R303) mirror scim_token_middleware.go:111 - a bare
		// context.Background() with no deadline parks indefinitely under pool
		// saturation and accumulates without bound; cap it at 5s.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v.pool.Exec(ctx,
			`UPDATE api_keys SET last_used_at = NOW() WHERE id = $1`,
			keyID)
	}()

	return tenantID, "", scopes, nil
}

// Invalidate removes cached API key entries for the given keyID (UUID).
// Cache keys are sha256Hex(fullKey), but we only have keyID at invalidation
// time, so we Range to find and delete all matching entries for that UUID.
func (v *DBAPIKeyValidator) Invalidate(keyID string) {
	v.cache.Range(func(cacheKey, val any) bool {
		if ck, ok := val.(*cachedKey); ok && ck.keyID == keyID {
			v.cache.Delete(cacheKey)
		}
		return true
	})
}

// InvalidateAll clears all cached API key entries. Call this when the gateway
// needs to force-refresh all keys (e.g., after a security incident).
func (v *DBAPIKeyValidator) InvalidateAll() {
	v.cache.Range(func(key, _ any) bool {
		v.cache.Delete(key)
		return true
	})
}

// parseAPIKeyID extracts the UUID from a key of format: ggid_sk_<uuid>_<rest>
func parseAPIKeyID(key string) (string, bool) {
	// Expected: ggid_sk_<uuid>_<random>
	if !strings.HasPrefix(key, "ggid_sk_") {
		return "", false
	}
	rest := key[len("ggid_sk_"):]
	// UUID is 36 chars (with dashes); followed by underscore + random
	if len(rest) < 38 { // 36 (uuid) + 1 (_) + at least 1 char
		return "", false
	}
	// Try to parse the first 36 chars as UUID
	uuidStr := rest[:36]
	if _, err := uuid.Parse(uuidStr); err != nil {
		return "", false
	}
	// Must be followed by underscore
	if rest[36] != '_' {
		return "", false
	}
	return uuidStr, true
}

// WithDBAPIKeyAuth wraps the given handler with DB-backed API key authentication.
// If the validator is nil (no DB configured), the handler is returned as-is.
func WithDBAPIKeyAuth(validator *DBAPIKeyValidator) func(http.Handler) http.Handler {
	if validator == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return APIKeyAuth(validator)
}

// extractAPIKeyFromRequest gets the API key from headers only (security: no query params).
func extractAPIKeyFromRequest(r *http.Request) string {
	key := r.Header.Get("X-API-Key")
	// Also check Authorization: ApiKey ggid_sk_*
	auth := r.Header.Get("Authorization")
	if key == "" && strings.HasPrefix(auth, "ApiKey ") {
		key = strings.TrimPrefix(auth, "ApiKey ")
	}
	return key
}

// APIKeyCacheInvalidator intercepts successful DELETE requests to
// /api/v1/auth/api-keys/{id} and /api/v1/api-keys/{id} and invalidates
// the corresponding cache entry in the DBAPIKeyValidator. This ensures
// that revoked keys are immediately rejected on the next request,
// without waiting for the cache TTL to expire.
//
// Must be placed in the middleware chain AFTER the reverse proxy so it
// can inspect the response status code.
func APIKeyCacheInvalidator(validator *DBAPIKeyValidator) func(http.Handler) http.Handler {
	if validator == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Fast path: only intercept DELETE on api-keys paths.
			if r.Method != http.MethodDelete {
				next.ServeHTTP(w, r)
				return
			}
			keyID := extractKeyIDFromPath(r.URL.Path)
			if keyID == "" {
				next.ServeHTTP(w, r)
				return
			}

			// Wrap ResponseWriter to capture status code.
			rw := &statusCaptureWriter{ResponseWriter: w, status: 0}
			next.ServeHTTP(rw, r)

			// If the delete succeeded, invalidate the cache entry.
			if rw.status >= 200 && rw.status < 300 {
				validator.Invalidate(keyID)
			}
		})
	}
}

// extractKeyIDFromPath parses the API key UUID from paths like:
//
//	/api/v1/auth/api-keys/{uuid}
//	/api/v1/api-keys/{uuid}
//	/api/v1/access-keys/{uuid}
//
// Returns empty string if the path doesn't match or the ID is not a valid UUID.
func extractKeyIDFromPath(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return ""
	}
	last := parts[len(parts)-1]
	if _, err := uuid.Parse(last); err != nil {
		return ""
	}
	// Verify this is an api-keys path
	parent := parts[len(parts)-2]
	if parent != "api-keys" && parent != "access-keys" {
		return ""
	}
	return last
}

// statusCaptureWriter wraps http.ResponseWriter to capture the status code.
type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
