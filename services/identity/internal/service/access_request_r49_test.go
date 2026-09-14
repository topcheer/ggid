package service

// (#642 R49) leg (d) of the #630 quad: a tenant:admin must not resolve
// another tenant's access request - 404, indistinguishable from absent.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/identity/internal/domain"
)

func TestAccessRequest_CrossTenantResolveDenied(t *testing.T) {
	svc := newTestAccessRequestService()
	ctx := context.Background()
	tenantA := uuid.New()
	tenantB := uuid.New()
	requester := uuid.New()
	approver := uuid.New()

	req, err := svc.CreateAccessRequest(ctx, tenantA, requester,
		domain.ResourceTypePermission, "perm:x", "why")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// tenant B admin, not platform-wide: must 404, not resolve.
	_, err = svc.ApproveAccessRequest(ctx, req.ID, approver, tenantB, false)
	if err == nil {
		t.Fatal("cross-tenant approve must fail")
	}

	// Deny side: same rule.
	req2, err := svc.CreateAccessRequest(ctx, tenantA, requester,
		domain.ResourceTypePermission, "perm:y", "why2")
	if err != nil {
		t.Fatalf("create2: %v", err)
	}
	_, err = svc.DenyAccessRequest(ctx, req2.ID, approver, "no", tenantB, false)
	if err == nil {
		t.Fatal("cross-tenant deny must fail")
	}

	// platform-wide caller of the home tenant resolves fine.
	if _, err := svc.ApproveAccessRequest(ctx, req2.ID, approver, tenantA, true); err != nil {
		t.Fatalf("same-tenant platform-wide resolve must pass, got %v", err)
	}
}
