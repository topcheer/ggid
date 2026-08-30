package service

import (
	"context"
	"testing"

	stderrors "errors"

	"github.com/google/uuid"
)

// (R18) Reuse-detection revocation must escalate family -> user+client ->
// client-wide. When the family revoke fails, the blast radius must stop at
// the affected user's own tokens (user+client) - NOT log out every user of
// the client (the pre-R18 behavior on any family-revoke error).
func TestRevokeFamily_EscalationLadderStopsAtUserClient(t *testing.T) {
	_, _, tokenRepo, _ := newFamilyTestService()
	tokenRepo.familyErr = stderrors.New("simulated family revoke infra failure")

	svc := &OAuthService{tokenRepo: tokenRepo}

	svc.revokeFamily(context.Background(), uuid.New(), uuid.New(), uuid.New(), "fam-1")

	if len(tokenRepo.familyRevoked) != 1 {
		t.Fatalf("family revoke must be attempted first, got %d attempts", len(tokenRepo.familyRevoked))
	}
	if tokenRepo.userClient != 1 {
		t.Fatalf("family failure must escalate to user+client tier exactly once, got %d", tokenRepo.userClient)
	}
	if tokenRepo.revokeAll != 0 {
		t.Fatalf("client-wide revoke must NOT fire when user+client succeeds, got %d", tokenRepo.revokeAll)
	}
}
