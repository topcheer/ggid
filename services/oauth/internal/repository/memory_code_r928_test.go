package repository

import (
	"context"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// (#928 R48) memory-mode ConsumeCode must reject expired/used codes --
// the PG twin (consumeCodeSQL: used=false AND expires_at>NOW()) and the
// mock contract in oauth_service_test.go already enforce this.
func TestMemoryConsumeCode_ExpiryRecheck_R928(t *testing.T) {
	repo := NewMemoryCodeRepository()
	ctx := context.Background()

	// Valid code: redeemable exactly once (single-use via delete).
	valid := &domain.AuthorizationCode{CodeHash: "h-valid", ExpiresAt: time.Now().Add(time.Minute)}
	repo.codes["h-valid"] = valid
	got, err := repo.ConsumeCode(ctx, "h-valid")
	if err != nil || got == nil {
		t.Fatalf("valid code: got=%v err=%v", got, err)
	}
	if _, err := repo.ConsumeCode(ctx, "h-valid"); err == nil {
		t.Fatal("second consume must fail (single-use delete)")
	}

	// Expired code: rejected, not redeemed (was: returned + deleted).
	expired := &domain.AuthorizationCode{CodeHash: "h-exp", ExpiresAt: time.Now().Add(-time.Second)}
	repo.codes["h-exp"] = expired
	if _, err := repo.ConsumeCode(ctx, "h-exp"); err == nil {
		t.Fatal("expired code must not be redeemable (#928)")
	}

	// Used-flag code: rejected.
	used := &domain.AuthorizationCode{CodeHash: "h-used", ExpiresAt: time.Now().Add(time.Minute), Used: true}
	repo.codes["h-used"] = used
	if _, err := repo.ConsumeCode(ctx, "h-used"); err == nil {
		t.Fatal("used-flag code must not be redeemable (#928)")
	}
}
