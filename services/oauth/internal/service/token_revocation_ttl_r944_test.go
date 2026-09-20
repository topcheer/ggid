package service

// (#944 R53) revokedTokens sweeper-compat nail: the unparseable-token
// revoke fallback used to Store(tokenHash, int64(0)) while the sweeper's
// int64 branch requires expUnix > 0 - those entries were never deleted
// (unbounded growth in no-Redis deployments / Redis outages). The fix
// stores a real now+24h expiry, mirroring the Redis leg's TTL.

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Leg 1 (behavioral): the expiry contract - within (now+23h, now+25h) and
// strictly > 0 so the existing sweeper int64 branch ages it out.
func TestUnparseableRevokeExpiry_Sweepable_R944(t *testing.T) {
	e := unparseableRevokeExpiry()
	if e <= 0 {
		t.Fatalf("expiry must be > 0 for the sweeper's int64 branch, got %d", e)
	}
	floor := time.Now().Add(23 * time.Hour).Unix()
	ceil := time.Now().Add(25 * time.Hour).Unix()
	if e < floor || e > ceil {
		t.Fatalf("expiry must mirror the 24h Redis TTL, got %d (want %d..%d)", e, floor, ceil)
	}
}

// Leg 2 (source nail): the literal int64(0) store must stay gone and the
// helper call must stay wired at the fallback store site.
func TestRevokeFallback_NoZeroExpiryStore_R944(t *testing.T) {
	b, err := os.ReadFile("token_revocation.go")
	if err != nil {
		t.Skipf("source nail skipped: %v", err)
	}
	src := string(b)
	if strings.Contains(src, "revokedTokens.Store(tokenHash, int64(0))") {
		t.Fatal("int64(0) store resurrected: exp==0 entries are never swept (#944)")
	}
	if !strings.Contains(src, "revokedTokens.Store(tokenHash, unparseableRevokeExpiry())") {
		t.Fatal("fallback store must use unparseableRevokeExpiry() (#944)")
	}
}
