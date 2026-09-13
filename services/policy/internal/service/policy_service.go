package service

import (
	"context"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

// PolicyRepo provides ABAC policy persistence operations.
type PolicyRepo interface {
	Create(ctx context.Context, p *domain.Policy) error
	GetByID(ctx context.Context, tenantID, id uuid.UUID) (*domain.Policy, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Policy, error)
	Delete(ctx context.Context, tenantID, id uuid.UUID) error
	// (#73 R34) Update mutates a policy in place (tenant-scoped, atomic,
	// attachment-preserving).
	Update(ctx context.Context, p *domain.Policy) error
	AttachPolicy(ctx context.Context, att *domain.PolicyAttachment) error
	DetachPolicy(ctx context.Context, policyID uuid.UUID, pt domain.PrincipalType, principalID uuid.UUID) error
	// (#62 R30) PrincipalExistsInTenant verifies the attachment target
	// belongs to the caller's tenant before a binding is written.
	PrincipalExistsInTenant(ctx context.Context, tenantID uuid.UUID, pt domain.PrincipalType, principalID uuid.UUID) (bool, error)
}

// PolicyService handles ABAC policy CRUD and attachment.
type PolicyService struct {
	policyRepo PolicyRepo
}

// NewPolicyService creates a new PolicyService.
func NewPolicyService(policyRepo PolicyRepo) *PolicyService {
	return &PolicyService{policyRepo: policyRepo}
}

// UserExistsInTenant (#575 F2 R28) backs the assign-role target-user
// tenant check - same repo predicate the #62 R30 AttachPolicy path uses.
func (s *PolicyService) UserExistsInTenant(ctx context.Context, tenantID, userID uuid.UUID) (bool, error) {
	return s.policyRepo.PrincipalExistsInTenant(ctx, tenantID, domain.PrincipalUser, userID)
}

// CreatePolicy creates a new ABAC policy.
func (s *PolicyService) CreatePolicy(ctx context.Context, p *domain.Policy) (*domain.Policy, error) {
	if p.Effect != domain.EffectAllow && p.Effect != domain.EffectDeny {
		return nil, errors.InvalidArgument("effect must be 'allow' or 'deny'")
	}
	// (#168 R67) policies.name is VARCHAR(100) and priority is INT -
	// unvalidated values used to surface as pgx errors wrapped into 500s.
	if len(p.Name) > 100 {
		return nil, errors.InvalidArgument("policy name too long (max 100)")
	}
	if p.Priority > 2147483647 || p.Priority < -2147483648 {
		return nil, errors.InvalidArgument("priority out of int32 range")
	}
	if p.Priority == 0 {
		if p.Effect == domain.EffectDeny {
			p.Priority = 100 // deny defaults to higher priority
		}
	}
	if err := s.policyRepo.Create(ctx, p); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create policy", err)
	}
	return p, nil
}

// GetPolicy retrieves a policy by ID with tenant scope.
func (s *PolicyService) UpdatePolicy(ctx context.Context, p *domain.Policy) error {
	// (#73 R34) Same validation as create, enforced BEFORE any mutation.
	if p.Effect != domain.EffectAllow && p.Effect != domain.EffectDeny {
		return errors.InvalidArgument("effect must be 'allow' or 'deny'")
	}
	// (#168 R67) same DB-boundary checks as create.
	if len(p.Name) > 100 {
		return errors.InvalidArgument("policy name too long (max 100)")
	}
	if p.Priority > 2147483647 || p.Priority < -2147483648 {
		return errors.InvalidArgument("priority out of int32 range")
	}
	if err := s.policyRepo.Update(ctx, p); err != nil {
		return errors.Wrap(errors.ErrInternal, "update policy", err)
	}
	return nil
}

func (s *PolicyService) GetPolicy(ctx context.Context, id uuid.UUID) (*domain.Policy, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "tenant context required", err)
	}
	return s.policyRepo.GetByID(ctx, tc.TenantID, id)
}

// ListPolicies lists policies for a tenant.
func (s *PolicyService) ListPolicies(ctx context.Context, tenantID uuid.UUID, page, pageSize int) ([]*domain.Policy, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.policyRepo.ListByTenant(ctx, tenantID, pageSize, offset)
}

// DeletePolicy deletes a policy and its attachments with tenant scope.
func (s *PolicyService) DeletePolicy(ctx context.Context, id uuid.UUID) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return errors.Wrap(errors.ErrInternal, "tenant context required", err)
	}
	return s.policyRepo.Delete(ctx, tc.TenantID, id)
}

// AttachPolicy attaches a policy to a principal (user, role, or group).
func (s *PolicyService) AttachPolicy(ctx context.Context, policyID uuid.UUID, principalType domain.PrincipalType, principalID uuid.UUID) error {
	// Verify policy exists.
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return errors.Wrap(errors.ErrInternal, "tenant context required", err)
	}
	if _, err := s.policyRepo.GetByID(ctx, tc.TenantID, policyID); err != nil {
		return err
	}
	// (#62 R30) Validate the PRINCIPAL's tenant too - previously only the
	// policy side was checked and a cross-tenant role/user/group UUID could
	// be bound (latent, since no consumer reads attachments yet, but a
	// poisoned binding waiting for one).
	ok, err := s.policyRepo.PrincipalExistsInTenant(ctx, tc.TenantID, principalType, principalID)
	if err != nil {
		return errors.Wrap(errors.ErrInternal, "validate principal", err)
	}
	if !ok {
		return errors.InvalidArgument("principal not found in caller tenant")
	}
	return s.policyRepo.AttachPolicy(ctx, &domain.PolicyAttachment{
		PolicyID:      policyID,
		PrincipalType: principalType,
		PrincipalID:   principalID,
	})
}

// DetachPolicy removes a policy attachment.
func (s *PolicyService) DetachPolicy(ctx context.Context, policyID uuid.UUID, principalType domain.PrincipalType, principalID uuid.UUID) error {
	// SECURITY (R26 P0): Verify tenant context and policy ownership —
	// previously allowed cross-tenant detachment by guessing UUIDs,
	// stripping RBAC protections from any tenant's principals.
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return errors.Wrap(errors.ErrInternal, "tenant context required", err)
	}
	if _, err := s.policyRepo.GetByID(ctx, tc.TenantID, policyID); err != nil {
		return err
	}
	// (#62 R30) Principal-side tenant validation, same rationale as Attach.
	ok, err := s.policyRepo.PrincipalExistsInTenant(ctx, tc.TenantID, principalType, principalID)
	if err != nil {
		return errors.Wrap(errors.ErrInternal, "validate principal", err)
	}
	if !ok {
		return errors.InvalidArgument("principal not found in caller tenant")
	}
	return s.policyRepo.DetachPolicy(ctx, policyID, principalType, principalID)
}
