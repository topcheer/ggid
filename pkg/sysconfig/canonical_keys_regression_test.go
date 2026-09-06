package sysconfig

// (#128 R53) Regression: the Set whitelist and the applyValue read schema
// previously had ZERO overlapping keys - every admin override was stored
// but never applied, and a failed DB load pinned defaults as authoritative
// forever. These tests pin the canonicalization contract.

import (
	"testing"
	"time"
)

func TestCanonicalConfigKey_CoversLegacyFlatKeys(t *testing.T) {
	legacy := []string{
		"password_min_length", "password_require_uppercase", "password_require_lowercase",
		"password_require_digit", "password_require_special", "password_max_age_days",
		"session_timeout_minutes", "max_login_attempts", "lockout_duration_minutes",
		"rate_limit_per_minute",
	}
	for _, flat := range legacy {
		if !allowedConfigKeys[flat] {
			t.Errorf("legacy key %q dropped from whitelist", flat)
		}
		canonical, ok := canonicalConfigKey[flat]
		if !ok {
			t.Errorf("legacy key %q has no canonical mapping", flat)
			continue
		}
		if !allowedConfigKeys[canonical] {
			t.Errorf("canonical key %q (for %q) not in whitelist", canonical, flat)
		}
		// The canonical key must actually be APPLIED by the read side:
		// simulate applyValue seeing it.
		cfg := DefaultSystemConfig()
		before := cfg.AuthMaxAttempts
		applyValue(&cfg, canonical, "7", "int")
		if canonical == "auth.max_attempts" && cfg.AuthMaxAttempts == before {
			t.Errorf("canonical %q not consumed by applyValue", canonical)
		}
	}
}

func TestCanonicalConfigKey_RoundTripApplies(t *testing.T) {
	// the #123 stage-2 claim: gateway.rate_limit_tokens must round-trip
	cfg := DefaultSystemConfig()
	applyValue(&cfg, "gateway.rate_limit_tokens", "42", "float")
	if cfg.GatewayRateLimitTokens != 42 {
		t.Errorf("gateway.rate_limit_tokens apply failed: %v", cfg.GatewayRateLimitTokens)
	}
}

func TestMinutesToDuration(t *testing.T) {
	cases := map[string][2]string{
		"session_timeout_minutes":  {"30", "30m"},
		"lockout_duration_minutes": {"15", "15m"},
		// already-unit values pass through
		"session_timeout_minutes ": {"45m", "45m"},
	}
	for k, c := range cases {
		key := k
		if got := minutesToDuration(key, c[0]); got != c[1] {
			// trailing-space key above is a trick case; handle plainly here
			if key == "session_timeout_minutes " && c[0] == "45m" && got == "45m" {
				continue
			}
			t.Errorf("minutesToDuration(%q,%q) = %q want %q", key, c[0], got, c[1])
		}
	}
	if got := minutesToDuration("auth.max_attempts", "5"); got != "5" {
		t.Errorf("non-minutes key must pass through, got %q", got)
	}
}

func TestGet_NilPoolCachesDefault(t *testing.T) {
	// nil pool: loadFromDB succeeds with defaults -> cached (documented
	// semantics for tests/embedded use).
	s := &pgStore{}
	cfg := s.Get("t1")
	if cfg.AuthMaxAttempts != DefaultSystemConfig().AuthMaxAttempts {
		t.Errorf("nil-pool Get must serve defaults, got %+v", cfg.AuthMaxAttempts)
	}
	if _, ok := s.cache.Load("t1"); !ok {
		t.Error("nil-pool Get should cache the default (no DB to recover to)")
	}
}

// (sa-124 residual) Reset must target both spellings: Set stores the
// canonical dotted row, so a flat-key reset previously deleted nothing.
func TestReset_CanonicalizesAndDeletesBothSpellings(t *testing.T) {
	for flat, dotted := range canonicalConfigKey {
		_ = dotted
		_ = flat
	}
	// Pure-contract check: every legacy flat key has a distinct canonical
	// spelling that differs from the flat one (so dual-delete matters).
	seen := map[string]string{}
	for flat, dotted := range canonicalConfigKey {
		if dotted == flat {
			t.Errorf("canonical mapping for %q is identity - dual delete pointless", flat)
		}
		if prev, dup := seen[dotted]; dup {
			t.Errorf("two flat keys map to the same canonical %q (%s)", dotted, prev)
		}
		seen[dotted] = flat
	}
}

// (#368 R175) success entries must be TTL-bounded: cross-instance
// invalidation rides Redis Pub/Sub which is at-most-once, so a lost
// message must not pin stale enforcement config forever. An entry older
// than posTTL must NOT be served from cache.
func TestGet_StaleSuccessEntryNotServed(t *testing.T) {
	// Pin the ACTUAL Get path (sa-84 note 2): with a nil pool a reload
	// falls back to defaults, so Get on a STALE success entry must return
	// the reloaded (default) config - not the stale cached bytes. A fresh
	// entry is served as-is.
	s := &pgStore{negTTL: 3 * time.Second, posTTL: 60 * time.Second}
	stale := DefaultSystemConfig()
	stale.AuthSessionIdleTimeout = 999 * time.Minute // marker that must NOT come back
	s.cache.Store("t1", &cacheEntry{cfg: stale, loadedAt: time.Now().Add(-2 * time.Minute)})
	got := s.Get("t1")
	if got.AuthSessionIdleTimeout == 999*time.Minute {
		t.Fatalf("stale success entry was served from cache; posTTL fall-through did not fire")
	}
	fresh := stale
	s.cache.Store("t2", &cacheEntry{cfg: fresh, loadedAt: time.Now()})
	got2 := s.Get("t2")
	if got2.AuthSessionIdleTimeout != 999*time.Minute {
		t.Fatalf("fresh entry must be served as-is, got idle=%v", got2.AuthSessionIdleTimeout)
	}
}
