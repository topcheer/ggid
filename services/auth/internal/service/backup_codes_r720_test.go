package service

// (#720 R76 sa-45 P2-3) pins: backup codes hash to the deterministic
// hmac1 fast-lookup format (no argon2 KDF on ~40-bit high-entropy codes
// behind password+MFA auth), verify via constant-time match, and legacy
// argon2 rows remain verifiable until rotation.

import (
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestBackupCodes_FastLookupFormat_R720(t *testing.T) {
	svc := NewBackupCodeService(NewInMemBackupCodeRepo())
	userID := uuid.New()
	ctx := newBackupCtx()

	codes, err := svc.GenerateBackupCodes(ctx, userID)
	if err != nil {
		t.Fatalf("GenerateBackupCodes: %v", err)
	}
	if len(codes) != 10 {
		t.Fatalf("expected 10 codes, got %d", len(codes))
	}
	for _, c := range codes {
		if !crypto.MatchBackupCodeHash(c, crypto.HashBackupCode(c)) {
			t.Fatalf("code %q does not round-trip through HashBackupCode/MatchBackupCodeHash", c)
		}
	}
	// Wrong code must not match a stored hmac1 hash.
	if crypto.MatchBackupCodeHash("WRONG-CODE", crypto.HashBackupCode(codes[0])) {
		t.Fatal("wrong code matched stored hmac1 hash")
	}
	// Helper hygiene: legacy argon2 rows are flagged, hmac1 rows are not.
	if !crypto.IsLegacyBackupCodeHash("$argon2id$v=19$m=65536,t=3") {
		t.Fatal("argon2 prefix not detected as legacy")
	}
	if crypto.IsLegacyBackupCodeHash(crypto.HashBackupCode(codes[0])) {
		t.Fatal("hmac1 row misclassified as legacy")
	}

	// Generated rows verify through the normal path (repo-backed).
	tc, _ := tenant.FromContext(ctx)
	if err := svc.VerifyBackupCode(ctx, tc.TenantID, userID, codes[3]); err != nil {
		t.Fatalf("VerifyBackupCode hmac1 code: %v", err)
	}
	if err := svc.VerifyBackupCode(ctx, tc.TenantID, userID, codes[3]); err == nil {
		t.Fatal("single-use violated for hmac1 row")
	}
}

func TestBackupCodes_LegacyArgon2StillVerifies_R720(t *testing.T) {
	repo := &inMemBackupCodeRepo{codes: make(map[uuid.UUID]*BackupCode)}
	svc := NewBackupCodeService(repo)
	userID := uuid.New()
	ctx := newBackupCtx()
	tc, _ := tenant.FromContext(ctx)

	// Simulate a pre-R76 row: slow-format argon2 hash.
	const plain = "ABCD-2345"
	legacyHash, err := crypto.HashPassword(plain)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if err := repo.Create(ctx, []*BackupCode{{
		ID:       uuid.New(),
		TenantID: tc.TenantID,
		UserID:   userID,
		CodeHash: legacyHash,
	}}); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	if err := svc.VerifyBackupCode(ctx, tc.TenantID, userID, plain); err != nil {
		t.Fatalf("legacy argon2 row no longer verifies: %v", err)
	}
	if err := svc.VerifyBackupCode(ctx, tc.TenantID, userID, "ZZZZ-9999"); err == nil {
		t.Fatal("bogus code accepted against legacy row")
	}
}
