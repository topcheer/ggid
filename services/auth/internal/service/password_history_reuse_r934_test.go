package service

// (#934 R50) CheckHistory malformed-entry legs, nailing the sa-69 P2 ledger #5
// fix: previously a VerifyPassword error (unknown hash format - e.g. plaintext
// or foreign-format secrets written directly to credentials.secret by bulk
// import, later rotated into credential_history) was silently skipped, letting
// a user reuse that exact old value verbatim. The fix falls back to
// constant-time equality for malformed entries only.
//
// Legs:
//  1. malformed plaintext entry == new password  -> ErrPasswordReused (blocked)
//  2. malformed plaintext entry != new password  -> nil (legitimate pass-through)
//  3. well-formed argon2id entry == new password -> ErrPasswordReused (regression:
//     the fallback must not weaken the primary hash-verification path)

import (
	"context"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
)

type historyStubRepo struct {
	CredentialRepo // embed interface; only GetHistory is exercised here
	entries        []domain.CredentialHistoryEntry
}

func (s *historyStubRepo) GetHistory(ctx context.Context, tenantID, userID uuid.UUID, limit int) ([]domain.CredentialHistoryEntry, error) {
	return s.entries, nil
}

func newHistoryTestService(t *testing.T, entries []domain.CredentialHistoryEntry) *PasswordService {
	t.Helper()
	return NewPasswordService(
		conf.PasswordPolicy{HistoryCount: len(entries)},
		&historyStubRepo{entries: entries},
		nil,
	)
}

func TestCheckHistory_MalformedLegacyEntry_PlaintextReuseBlocked_R934(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	userID := uuid.New()

	// Leg 1: malformed (plaintext) history entry matching the new password.
	svc := newHistoryTestService(t, []domain.CredentialHistoryEntry{
		{Secret: "legacy-plaintext-old-pw"},
	})
	if err := svc.CheckHistory(ctx, tenantID, userID, "legacy-plaintext-old-pw"); err != ErrPasswordReused {
		t.Fatalf("leg1: expected ErrPasswordReused for verbatim reuse of malformed legacy entry, got %v", err)
	}

	// Leg 2: malformed entry that does NOT match must not block.
	svc = newHistoryTestService(t, []domain.CredentialHistoryEntry{
		{Secret: "legacy-plaintext-old-pw"},
	})
	if err := svc.CheckHistory(ctx, tenantID, userID, "totally-different-new-pw"); err != nil {
		t.Fatalf("leg2: expected nil for non-matching malformed entry, got %v", err)
	}

	// Leg 3 (regression guard): well-formed argon2id entry still blocks reuse.
	hashed, err := crypto.HashPassword("argon2-hashed-old-pw")
	if err != nil {
		t.Fatalf("leg3 setup: HashPassword: %v", err)
	}
	svc = newHistoryTestService(t, []domain.CredentialHistoryEntry{
		{Secret: hashed},
	})
	if err := svc.CheckHistory(ctx, tenantID, userID, "argon2-hashed-old-pw"); err != ErrPasswordReused {
		t.Fatalf("leg3: expected ErrPasswordReused for well-formed hash reuse, got %v", err)
	}
}
