package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// The in-memory repository's half of the refresh replay grace: it mirrors the
// PostgreSQL statements (pg_repo.go), so its semantics are pinned here the
// same way the database test pins them.

// replayRow stores one unused refresh token for a tenant, in a family, and
// returns its hash.
func replayRow(t *testing.T, r *MemoryIDTokenRepository, tenantID uuid.UUID, familyID string) string {
	t.Helper()
	hash := "hash-" + uuid.NewString()
	err := r.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: tenantID, ClientID: uuid.New(), UserID: uuid.New(),
		TokenHash: hash, Scope: []string{"openid"}, FamilyID: familyID,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return hash
}

func TestMemoryIDTokenRepo_RefreshReplayClaim(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryIDTokenRepository()
	tenant := uuid.New()
	family := func(name string) string { return "fam-" + name }
	grace := 30 * time.Second

	// Not consumed by a rotation: no grace - even with a live token beside it.
	fresh := replayRow(t, r, tenant, family("fresh"))
	replayRow(t, r, tenant, family("fresh"))
	if claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, fresh, family("fresh"), grace); err != nil || claimed {
		t.Errorf("an unused token: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// Consumed, with its successor live beside it: used_at is set, the first
	// claim wins and reports it, the second does not.
	a := replayRow(t, r, tenant, family("a"))
	replayRow(t, r, tenant, family("a"))
	if consumed, err := r.ConsumeRefreshToken(ctx, tenant, a); err != nil || !consumed {
		t.Fatalf("consume a: consumed=%v err=%v", consumed, err)
	}
	rec, err := r.GetRefreshToken(ctx, tenant, a)
	if err != nil || rec == nil || rec.UsedAt == nil {
		t.Fatalf("after a rotation used_at is not set (err %v)", err)
	}
	claimed, usedAt, err := r.ClaimRefreshReplay(ctx, tenant, a, family("a"), grace)
	if err != nil || !claimed || !usedAt.Equal(*rec.UsedAt) {
		t.Fatalf("first claim: claimed=%v usedAt=%v err=%v", claimed, usedAt, err)
	}
	if rec, _ = r.GetRefreshToken(ctx, tenant, a); rec.ReplayedAt == nil {
		t.Error("the accepted replay left replayed_at nil")
	}
	if claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, a, family("a"), grace); err != nil || claimed {
		t.Errorf("second claim: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// The family lost its live token (a sweep, a sign-out of every session):
	// nothing is left to make good, so no grace.
	b := replayRow(t, r, tenant, family("b"))
	replayRow(t, r, tenant, family("b"))
	if _, err := r.ConsumeRefreshToken(ctx, tenant, b); err != nil {
		t.Fatalf("consume b: %v", err)
	}
	if err := r.RevokeRefreshTokensByFamily(ctx, tenant, family("b")); err != nil {
		t.Fatalf("sweep b: %v", err)
	}
	if claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, b, family("b"), grace); err != nil || claimed {
		t.Errorf("a consumed token whose family holds no live token: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// Outside the window.
	c := replayRow(t, r, tenant, family("c"))
	replayRow(t, r, tenant, family("c"))
	if _, err := r.ConsumeRefreshToken(ctx, tenant, c); err != nil {
		t.Fatalf("consume c: %v", err)
	}
	if claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, c, family("c"), time.Nanosecond); err != nil || claimed {
		t.Errorf("outside the window: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// Revoked on logout (RFC 7009): no used_at was ever written.
	d := replayRow(t, r, tenant, family("d"))
	if err := r.RevokeRefreshToken(ctx, tenant, d); err != nil {
		t.Fatalf("revoke d: %v", err)
	}
	if claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, d, family("d"), grace); err != nil || claimed {
		t.Errorf("a token revoked on logout: claimed=%v err=%v, want false <nil>", claimed, err)
	}

	// Another tenant cannot claim it.
	if claimed, _, err := r.ClaimRefreshReplay(ctx, uuid.New(), a, family("a"), grace); err != nil || claimed {
		t.Errorf("another tenant's claim: claimed=%v err=%v, want false <nil>", claimed, err)
	}
}

// The family sweep marks every token of that family, and nothing else; the
// live count is what the replay checks after it issued its pair.
func TestMemoryIDTokenRepo_RevokeRefreshTokensByFamilyAndCount(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryIDTokenRepository()
	tenant, other := uuid.New(), uuid.New()
	mine := replayRow(t, r, tenant, "fam-x")
	sibling := replayRow(t, r, tenant, "fam-x")
	otherFamily := replayRow(t, r, tenant, "fam-y")
	otherTenant := replayRow(t, r, other, "fam-x")

	if n, err := r.CountLiveRefreshTokensByFamily(ctx, tenant, "fam-x"); err != nil || n != 2 {
		t.Fatalf("live tokens before the sweep: %d (err %v), want 2", n, err)
	}
	if err := r.RevokeRefreshTokensByFamily(ctx, tenant, "fam-x"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for name, hash := range map[string]string{"a token": mine, "its sibling": sibling} {
		if rec, _ := r.GetRefreshToken(ctx, tenant, hash); rec == nil || !rec.Revoked {
			t.Errorf("%s of the family is not revoked", name)
		}
	}
	if rec, _ := r.GetRefreshToken(ctx, tenant, otherFamily); rec == nil || rec.Revoked {
		t.Error("another family's token was revoked")
	}
	if rec, _ := r.GetRefreshToken(ctx, other, otherTenant); rec == nil || rec.Revoked {
		t.Error("another tenant's token was revoked")
	}
	if n, err := r.CountLiveRefreshTokensByFamily(ctx, tenant, "fam-x"); err != nil || n != 0 {
		t.Errorf("live tokens after the sweep: %d (err %v), want 0", n, err)
	}
}

// Racing claims of one freshly consumed token: exactly one wins.
func TestMemoryIDTokenRepo_RefreshReplayClaimWinsOnce(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryIDTokenRepository()
	tenant := uuid.New()
	hash := replayRow(t, r, tenant, "fam-race")
	replayRow(t, r, tenant, "fam-race") // the live successor
	if _, err := r.ConsumeRefreshToken(ctx, tenant, hash); err != nil {
		t.Fatalf("consume: %v", err)
	}

	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, _, err := r.ClaimRefreshReplay(ctx, tenant, hash, "fam-race", 30*time.Second)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			if claimed {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d of %d racing claims won, want exactly 1", wins, n)
	}
}
