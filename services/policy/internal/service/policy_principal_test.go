package service

// (#62 R30) Regression: AttachPolicy/DetachPolicy must reject principals
// that do not belong to the caller's tenant (previously only the policy
// side was validated - a latent cross-tenant binding).

import (
	"context"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

func policyTenantCtx(t *testing.T) context.Context {
	t.Helper()
	return tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
}

func TestAttachPolicy_ForeignPrincipalRejected(t *testing.T) {
	policyID := uuid.New()
	mock := &mockPolicyRepo{policies: map[uuid.UUID]*domain.Policy{
		policyID: {ID: policyID},
	}}
	svc := NewPolicyService(mock)

	// Attach must succeed when the principal is tenant-local.
	if err := svc.AttachPolicy(policyTenantCtx(t), policyID, domain.PrincipalRole, uuid.New()); err != nil {
		t.Fatalf("local principal attach failed: %v", err)
	}

	// Foreign principal (repo reports not-in-tenant) must be rejected.
	mock.principalMissing = true
	if err := svc.AttachPolicy(policyTenantCtx(t), policyID, domain.PrincipalRole, uuid.New()); err == nil {
		t.Fatal("foreign principal attach must be rejected")
	}
	if err := svc.DetachPolicy(policyTenantCtx(t), policyID, domain.PrincipalRole, uuid.New()); err == nil {
		t.Fatal("foreign principal detach must be rejected")
	}
}
