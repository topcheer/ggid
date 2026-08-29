package server

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

// #2 regression: nil pool must never validate an SP (fail closed - no
// signed assertion is ever minted without a working registry lookup).
// (#8) nil pool is an infrastructure error, not "unregistered".
func TestValidateSPRegistration_FailClosedOnNilPool(t *testing.T) {
	reg, err := validateSPRegistration(context.Background(), nil, "https://sp.example.com", "https://sp.example.com/acs")
	if reg || err == nil {
		t.Fatal("nil pool must fail closed with an error")
	}
}

// #2 regression: empty entityID or ACS URL (failed AuthnRequest parse)
// must never validate.
func TestValidateSPRegistration_RejectsEmptyInputs(t *testing.T) {
	cases := []struct{ entity, acs string }{
		{"", "https://sp.example.com/acs"},
		{"https://sp.example.com", ""},
		{"", ""},
	}
	for _, c := range cases {
		reg, err := validateSPRegistration(context.Background(), nil, c.entity, c.acs)
		if reg || err != nil {
			t.Fatalf("empty input (%q, %q): reg=%v err=%v - must be (false, nil) i.e. 400 not 503", c.entity, c.acs, reg, err)
		}
	}
}

// #5 regression: oversized entityID / ACS URL values must never reach the DB.
func TestValidateSPRegistration_RejectsOversizedInputs(t *testing.T) {
	reg, err := validateSPRegistration(context.Background(), nil, strings.Repeat("e", 1025), "https://sp.example.com/acs")
	if reg || err != nil {
		t.Fatal("oversized entityID must be (false, nil)")
	}
	reg, err = validateSPRegistration(context.Background(), nil, "https://sp.example.com", strings.Repeat("a", 2049))
	if reg || err != nil {
		t.Fatal("oversized acsURL must be (false, nil)")
	}
	// Boundary: exactly at the caps passes the length gate; nil pool still errors.
	if _, err := validateSPRegistration(context.Background(), nil, strings.Repeat("e", 1024), strings.Repeat("a", 2048)); err == nil {
		t.Fatal("nil pool must return an error regardless of length")
	}
}

// #5 unit: truncateForLog caps attacker-controlled strings (rune-safe).
func TestTruncateForLog(t *testing.T) {
	if got := truncateForLog(strings.Repeat("x", 300), 64); len(got) != 64+len("...(truncated)") {
		t.Fatalf("expected 64 chars + suffix, got %d", len(got))
	}
	if got := truncateForLog("short", 64); got != "short" {
		t.Fatalf("short string must pass through, got %q", got)
	}
	// (#9) multi-byte runes are not split mid-sequence.
	got := truncateForLog(strings.Repeat("\u4e2d", 100), 10) // 3-byte runes, cut at byte 10 = mid-rune
	if !utf8.ValidString(got) {
		t.Fatalf("truncated string must be valid UTF-8, got %q", got)
	}
}

// Integration test (requires TEST_DATABASE_URL with migration 054 applied):
// registered SP validates; unregistered SP does not.
func TestValidateSPRegistration_RegistryLookup(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; registry lookup test skipped")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	const entity = "https://sp.test.example.com/metadata"
	const acs = "https://sp.test.example.com/acs"
	_, _ = pool.Exec(context.Background(),
		`INSERT INTO saml_service_providers (entity_id, acs_url, name) VALUES ($1, $2, 'registry test')
		 ON CONFLICT (entity_id, acs_url) DO NOTHING`, entity, acs)
	defer pool.Exec(context.Background(),
		`DELETE FROM saml_service_providers WHERE entity_id = $1`, entity)

	if !validateSPRegistration2(t, pool, entity, acs) {
		t.Fatal("registered SP must validate")
	}
	if validateSPRegistration2(t, pool, "https://evil.example.com", "https://evil.example.com/acs") {
		t.Fatal("unregistered SP must NOT validate (no signed assertion for attacker-chosen ACS)")
	}
}

// validateSPRegistration2 asserts the (bool, error) contract for the happy path.
func validateSPRegistration2(t *testing.T, pool *pgxpool.Pool, entity, acs string) bool {
	t.Helper()
	reg, err := validateSPRegistration(context.Background(), pool, entity, acs)
	if err != nil {
		t.Fatalf("unexpected lookup error for %s: %v", entity, err)
	}
	return reg
}
