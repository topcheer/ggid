package sysconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"golang.org/x/sync/singleflight"
	"log"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// PubSubChannel is the Redis channel name for config change notifications.
const PubSubChannel = "ggid:config:changed"

// Store provides hot-reloadable system configuration.
// Priority: DB > env > default. If DB/Redis is down, uses last-known + defaults.
type Store interface {
	// Get returns the current config for a tenant.
	Get(tenantID string) SystemConfig
	// Set updates a single config key for a tenant and broadcasts the change.
	Set(ctx context.Context, tenantID, key, value string) error
	// Reset removes a single config key, reverting to default.
	Reset(ctx context.Context, tenantID, key string) error
	// GetAll returns metadata for all keys (for API responses).
	GetAll(tenantID string) []ConfigKey
	// Close releases resources.
	Close() error
}

// pgStore is the production Store backed by PostgreSQL + Redis Pub/Sub.
type pgStore struct {
	pool    *pgxpool.Pool
	rdb     *redis.Client
	cache   sync.Map // tenantID → *cacheEntry
	sfGroup singleflightGroup
	negTTL  time.Duration // how long a failed load suppresses re-queries
	posTTL  time.Duration // (#368) bounded staleness for SUCCESS entries
}

// singleflightGroup collapses concurrent loads per tenant (#134).
type singleflightGroup struct{ g singleflight.Group }

func (sg *singleflightGroup) Do(key string, fn func() (any, error)) (any, error, bool) {
	return sg.g.Do(key, fn)
}

// cacheEntry pairs a config with an optional load-failure timestamp for
// short negative caching (#134): during the window the default config is
// served WITHOUT re-querying, so a DB outage cannot stampede the pool or
// block every caller for the 3s query timeout; after the window the next
// Get retries, preserving #128's no-pin-forever property.
type cacheEntry struct {
	cfg      SystemConfig
	failedAt time.Time // zero on success entries
	loadedAt time.Time // (#368) success-entry freshness bound
}

func (e *cacheEntry) failed() bool { return !e.failedAt.IsZero() }

// NewStore creates a new config store.
// pool: PostgreSQL connection for persistence.
// rdb: Redis client for caching + Pub/Sub. May be nil (degrades to DB-only).
func NewStore(pool *pgxpool.Pool, rdb *redis.Client) Store {
	s := &pgStore{pool: pool, rdb: rdb, negTTL: 3 * time.Second, posTTL: 60 * time.Second}
	if rdb != nil {
		go s.subscribe()
	}
	return s
}

// Get returns the cached config, loading from DB if needed.
func (s *pgStore) Get(tenantID string) SystemConfig {
	if v, ok := s.cache.Load(tenantID); ok {
		if e, ok2 := v.(*cacheEntry); ok2 {
			if e.failed() && time.Since(e.failedAt) < s.negTTL {
				// (#134) within the negative window: serve defaults
				// without re-querying (bounded, unlike #128's pin).
				return e.cfg
			}
			if !e.failed() {
				// (#368 R175) cross-instance invalidation travels over Redis
				// Pub/Sub, which is at-most-once: a lost message (publish
				// during a Redis blip, or a subscriber reconnect window)
				// used to pin the OLD enforcement config on this replica
				// until restart. A bounded success TTL re-queries at most
				// once per posTTL, converging any missed invalidation.
				if time.Since(e.loadedAt) < s.posTTL {
					return e.cfg
				}
				// stale success entry: fall through to reload.
			}
			// stale failure entry past the window: fall through to reload.
		}
	}
	// Load from DB. (#128 R53) a failed load must not be pinned as
	// authoritative forever. (#134 R55) but a failed load must also not
	// be retried per request: session_timeout middleware calls Get on
	// every session-authenticated request, so a DB outage would block
	// each request up to the 3s timeout and stampede the pool. Negative
	// cache + singleflight: serve defaults within the negTTL window and
	// collapse concurrent misses into one load.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v, err, _ := s.sfGroup.Do(tenantID, func() (any, error) {
		return s.loadFromDB(ctx, tenantID)
	})
	cfg, _ := v.(SystemConfig)
	if err != nil {
		// refresh the negative entry so concurrent/serial callers share
		// the suppression window instead of each re-querying.
		s.cache.Store(tenantID, &cacheEntry{cfg: cfg, failedAt: time.Now()})
		return cfg
	}
	s.cache.Store(tenantID, &cacheEntry{cfg: cfg, loadedAt: time.Now()})
	return cfg
}

// loadFromDB reads all overrides for a tenant from the DB and applies them
// on top of the default config.
func (s *pgStore) loadFromDB(ctx context.Context, tenantID string) (SystemConfig, error) {
	cfg := DefaultSystemConfig()
	if s.pool == nil {
		return cfg, nil
	}
	rows, err := s.pool.Query(ctx,
		"SELECT key, value, value_type FROM system_config WHERE tenant_id = $1", tenantID)
	if err != nil {
		log.Printf("sysconfig: failed to load from DB for tenant %s: %v (not caching defaults)", tenantID, err)
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value, valueType string
		if err := rows.Scan(&key, &value, &valueType); err != nil {
			// (#128 R53) a corrupt row previously skipped silently; keep
			// skipping (partial data beats no data) but surface it.
			log.Printf("sysconfig: corrupt row skipped for tenant %s: %v", tenantID, err)
			continue
		}
		applyValue(&cfg, key, value, valueType)
	}
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// canonicalConfigKey maps the legacy flat key names (still sent by the
// console) to the canonical dotted names that applyValue() - the read
// side - understands. (#128 R53) previously the Set whitelist accepted
// only flat names while applyValue read only dotted names: NO key was
// both settable and applicable, so every admin override was stored but
// silently never applied (every Get returned defaults regardless of DB).
var canonicalConfigKey = map[string]string{
	"password_min_length":        "auth.password_min_length",
	"password_require_uppercase": "auth.password_require_upper",
	"password_require_lowercase": "auth.password_require_lower",
	"password_require_digit":     "auth.password_require_digit",
	"password_require_special":   "auth.password_require_special",
	"password_max_age_days":      "auth.password_max_age_days",
	"session_timeout_minutes":    "auth.session_idle_timeout",
	"max_login_attempts":         "auth.max_attempts",
	"lockout_duration_minutes":   "auth.lock_duration",
	"rate_limit_per_minute":      "auth.rate_limit_per_minute",
}

// minutesToDuration converts a legacy bare-minutes value ("30") to a
// duration string ("30m") for the two keys whose canonical form is a
// duration. Dotted keys are expected to already carry units ("30m").
func minutesToDuration(key, value string) string {
	switch key {
	case "session_timeout_minutes", "lockout_duration_minutes":
		if value != "" && !strings.ContainsAny(value, "smhd") {
			return value + "m"
		}
	}
	return value
}

// allowedConfigKeys is the whitelist of keys that can be set via Set():
// the canonical dotted names plus the legacy flat aliases (canonicalized
// on write). Prevents arbitrary key injection that could overwrite
// security-critical settings.
var allowedConfigKeys = map[string]bool{
	"password_min_length":          true,
	"password_require_uppercase":   true,
	"password_require_lowercase":   true,
	"password_require_digit":       true,
	"password_require_special":     true,
	"password_max_age_days":        true,
	"session_timeout_minutes":      true,
	"mfa_required":                 true,
	"mfa_issuer":                   true,
	"max_login_attempts":           true,
	"lockout_duration_minutes":     true,
	"oauth_access_token_ttl":       true,
	"oauth_refresh_token_ttl":      true,
	"oauth_authorization_code_ttl": true,
	"oauth_pkce_required":          true,
	"oauth_dcr_allowed":            true,
	"audit_retention_days":         true,
	"webhook_max_retries":          true,
	"webhook_timeout_seconds":      true,
	"saml_idp_metadata_url":        true,
	"scim_enabled":                 true,
	"scim_base_url":                true,
	"email_verification_required":  true,
	"registration_disabled":        true,
	"tenant_name":                  true,
	"rate_limit_per_minute":        true,
	// canonical dotted names (read-side schema)
	"auth.max_attempts":                 true,
	"auth.lock_duration":                true,
	"auth.rate_limit_per_minute":        true,
	"auth.session_idle_timeout":         true,
	"auth.session_absolute_timeout":     true,
	"auth.session_max_concurrent":       true,
	"auth.password_min_length":          true,
	"auth.password_require_upper":       true,
	"auth.password_require_lower":       true,
	"auth.password_require_digit":       true,
	"auth.password_require_special":     true,
	"auth.password_max_age_days":        true,
	"auth.password_history_count":       true,
	"gateway.rate_limit_tokens":         true,
	"gateway.rate_limit_refill_per_sec": true,
	"gateway.upstream_timeout":          true,
	"gateway.body_size_limit":           true,
}

// Set updates a config key in the DB, refreshes the cache, and broadcasts via Pub/Sub.
func (s *pgStore) Set(ctx context.Context, tenantID, key, value string) error {
	// SECURITY: Enforce key whitelist to prevent arbitrary config injection.
	if !allowedConfigKeys[key] {
		return fmt.Errorf("unknown config key: %s", key)
	}
	// (#128 R53) canonicalize: legacy flat names are stored under their
	// dotted names so the read side (applyValue) actually applies them.
	canonical := key
	if c, ok := canonicalConfigKey[key]; ok {
		canonical = c
	}
	value = minutesToDuration(key, value)
	valueType := inferType(canonical, value)
	_, err := s.pool.Exec(ctx,
		`INSERT INTO system_config (tenant_id, key, value, value_type, updated_at)
		 VALUES ($1, $2, $3, $4, NOW())
		 ON CONFLICT (tenant_id, key) DO UPDATE SET value = $3, value_type = $4, updated_at = NOW()`,
		tenantID, canonical, value, valueType)
	if err != nil {
		return fmt.Errorf("failed to update config: %w", err)
	}
	// SECURITY: log config changes for audit trail.
	slog.Info("sysconfig updated", "tenant_id", tenantID, "key", canonical, "value_type", valueType)
	// Refresh cache; on a failed reload drop the entry so the next Get
	// retries instead of pinning a possibly-stale copy.
	if cfg, err := s.loadFromDB(ctx, tenantID); err != nil {
		s.cache.Delete(tenantID)
	} else {
		s.cache.Store(tenantID, &cacheEntry{cfg: cfg, loadedAt: time.Now()})
	}
	// Broadcast change
	s.broadcast(ctx, tenantID, canonical)
	return nil
}

// Reset removes a config key, reverting to default.
func (s *pgStore) Reset(ctx context.Context, tenantID, key string) error {
	// (sa-124 residual) delete BOTH the canonical (dotted) and the raw
	// (legacy flat) spellings: Set stores canonical rows, so resetting a
	// legacy flat key previously deleted a nonexistent row and reported
	// success while the override persisted.
	canonical := canonicalConfigKey[key]
	if canonical == "" {
		canonical = key
	}
	cmd, err := s.pool.Exec(ctx,
		"DELETE FROM system_config WHERE tenant_id = $1 AND key = ANY($2)", tenantID, []string{canonical, key})
	if err != nil {
		return fmt.Errorf("failed to reset config: %w", err)
	}
	_ = cmd
	if cfg, err := s.loadFromDB(ctx, tenantID); err != nil {
		s.cache.Delete(tenantID)
	} else {
		s.cache.Store(tenantID, &cacheEntry{cfg: cfg, loadedAt: time.Now()})
	}
	s.broadcast(ctx, tenantID, key)
	return nil
}

// GetAll returns all config keys with metadata.
func (s *pgStore) GetAll(tenantID string) []ConfigKey {
	cfg := s.Get(tenantID)
	return AllKeys(cfg)
}

// Close releases resources.
func (s *pgStore) Close() error {
	return nil
}

// subscribe listens for Pub/Sub messages and refreshes the affected tenant's cache.
func (s *pgStore) subscribe() {
	sub := s.rdb.Subscribe(context.Background(), PubSubChannel)
	defer sub.Close()
	ch := sub.Channel()
	for msg := range ch {
		var payload struct {
			TenantID string `json:"tenant_id"`
			Key      string `json:"key"`
		}
		if err := json.Unmarshal([]byte(msg.Payload), &payload); err != nil {
			continue
		}
		// Reload this tenant's config from DB; on failure drop the cache
		// entry so the next Get retries rather than pinning anything.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if cfg, err := s.loadFromDB(ctx, payload.TenantID); err != nil {
			s.cache.Delete(payload.TenantID)
		} else {
			// (#368 sa-84 note) 4th success store: stamp loadedAt here too, or every
			// broadcast leaves an instantly-stale entry forcing one redundant
			// reload per tenant on the next Get.
			s.cache.Store(payload.TenantID, &cacheEntry{cfg: cfg, loadedAt: time.Now()})
		}
		cancel()
		log.Printf("sysconfig: hot-reloaded config for tenant %s (key=%s)", payload.TenantID, payload.Key)
	}
}

// broadcast publishes a config change notification to all service instances.
func (s *pgStore) broadcast(ctx context.Context, tenantID, key string) {
	if s.rdb == nil {
		return
	}
	payload, err := json.Marshal(map[string]string{"tenant_id": tenantID, "key": key})
	if err != nil {
		log.Printf("sysconfig: failed to marshal broadcast payload: %v", err)
		return
	}
	if err := s.rdb.Publish(ctx, PubSubChannel, payload).Err(); err != nil {
		log.Printf("sysconfig: failed to broadcast change: %v", err)
	}
}

// applyValue sets a single field on SystemConfig based on the key name.
func applyValue(cfg *SystemConfig, key, value, valueType string) {
	switch key {
	case "auth.max_attempts":
		cfg.AuthMaxAttempts = atoiSafe(value, cfg.AuthMaxAttempts)
	case "auth.lock_duration":
		cfg.AuthLockDuration = parseDurationSafe(value, cfg.AuthLockDuration)
	case "auth.rate_limit_per_minute":
		cfg.AuthRateLimitPerMinute = atoiSafe(value, cfg.AuthRateLimitPerMinute)
	case "auth.session_idle_timeout":
		cfg.AuthSessionIdleTimeout = parseDurationSafe(value, cfg.AuthSessionIdleTimeout)
	case "auth.session_absolute_timeout":
		cfg.AuthSessionAbsoluteTimeout = parseDurationSafe(value, cfg.AuthSessionAbsoluteTimeout)
	case "auth.session_max_concurrent":
		cfg.AuthSessionMaxConcurrent = atoiSafe(value, cfg.AuthSessionMaxConcurrent)
	case "auth.password_min_length":
		cfg.AuthPasswordMinLength = atoiSafe(value, cfg.AuthPasswordMinLength)
	case "auth.password_require_upper":
		cfg.AuthPasswordRequireUpper = atobSafe(value, cfg.AuthPasswordRequireUpper)
	case "auth.password_require_lower":
		cfg.AuthPasswordRequireLower = atobSafe(value, cfg.AuthPasswordRequireLower)
	case "auth.password_require_digit":
		cfg.AuthPasswordRequireDigit = atobSafe(value, cfg.AuthPasswordRequireDigit)
	case "auth.password_require_special":
		cfg.AuthPasswordRequireSpecial = atobSafe(value, cfg.AuthPasswordRequireSpecial)
	case "auth.password_max_age_days":
		cfg.AuthPasswordMaxAgeDays = atoiSafe(value, cfg.AuthPasswordMaxAgeDays)
	case "auth.password_history_count":
		cfg.AuthPasswordHistoryCount = atoiSafe(value, cfg.AuthPasswordHistoryCount)
	case "gateway.rate_limit_tokens":
		cfg.GatewayRateLimitTokens = atofSafe(value, cfg.GatewayRateLimitTokens)
	case "gateway.rate_limit_refill_per_sec":
		cfg.GatewayRateLimitRefillPerSec = atofSafe(value, cfg.GatewayRateLimitRefillPerSec)
	case "gateway.upstream_timeout":
		cfg.GatewayUpstreamTimeout = parseDurationSafe(value, cfg.GatewayUpstreamTimeout)
	case "gateway.body_size_limit":
		cfg.GatewayBodySizeLimit = atoi64Safe(value, cfg.GatewayBodySizeLimit)
	}
}

// inferType determines the value_type from the key name.
func inferType(key, value string) string {
	switch key {
	case "auth.lock_duration", "auth.session_idle_timeout", "auth.session_absolute_timeout", "gateway.upstream_timeout":
		return "duration"
	case "auth.max_attempts", "auth.rate_limit_per_minute", "auth.session_max_concurrent",
		"auth.password_min_length", "auth.password_max_age_days", "auth.password_history_count",
		"gateway.body_size_limit":
		return "int"
	case "auth.password_require_upper", "auth.password_require_lower",
		"auth.password_require_digit", "auth.password_require_special":
		return "bool"
	case "gateway.rate_limit_tokens", "gateway.rate_limit_refill_per_sec":
		return "float"
	default:
		return "string"
	}
}

// --- parsing helpers ---

func atoiSafe(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func atoi64Safe(s string, def int64) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func atofSafe(s string, def float64) float64 {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return n
}

func atobSafe(s string, def bool) bool {
	b, err := strconv.ParseBool(s)
	if err != nil {
		return def
	}
	return b
}

func parseDurationSafe(s string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return def
	}
	return d
}
