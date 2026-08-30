package service

// (#64 R31) Regression: duplicate invites must be rejected instead of
// creating parallel membership rows that can both activate.

import (
	"context"
	"testing"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"
)

func TestInvite_DuplicateRejected(t *testing.T) {
	tenantID, userID, orgID := uuid.New(), uuid.New(), uuid.New()
	repo := &mockMemberRepo{members: map[uuid.UUID]*domain.Membership{}}
	svc := NewMembershipService(repo)

	first := &domain.Membership{UserID: userID, TenantID: tenantID, OrgID: orgID, Status: domain.MembershipInvited}
	if _, err := svc.Invite(context.Background(), first); err != nil {
		t.Fatalf("first invite failed: %v", err)
	}

	dup := &domain.Membership{UserID: userID, TenantID: tenantID, OrgID: orgID, Status: domain.MembershipInvited}
	if _, err := svc.Invite(context.Background(), dup); err == nil {
		t.Fatal("duplicate invite must be rejected")
	}

	if _, err := svc.Invite(context.Background(), &domain.Membership{
		UserID: uuid.New(), TenantID: tenantID, OrgID: orgID, Status: domain.MembershipInvited,
	}); err != nil {
		t.Fatalf("different-user invite should pass: %v", err)
	}
}
