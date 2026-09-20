package service

// (#961 R60) AssignRole/RevokeRole must reject scope_type values outside
// the DB ENUM vocabulary as ErrInvalidArgument (400) instead of letting
// them reach the INSERT/DELETE and blow up as 22P01 500s. The HTTP layer
// used to pass the literal "tenant" - not an ENUM member - so every
// single/bulk assign was a guaranteed 500.

import (
	"context"
	"testing"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

func TestAssignRole_InvalidScopeTypeRejected(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	err := svc.AssignRole(context.Background(), uuid.New(), uuid.New(),
		domain.ScopeType("tenant"), uuid.New(), uuid.New(), nil)
	if err == nil {
		t.Fatal("scope_type 'tenant' (not a DB ENUM member) must be rejected")
	}
	if ge, ok := errors.AsGGIDError(err); !ok || ge.Code != errors.ErrInvalidArgument {
		t.Fatalf("must map to ErrInvalidArgument (400), got %v", err)
	}
}

func TestRevokeRole_InvalidScopeTypeRejected(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	err := svc.RevokeRole(context.Background(), uuid.New(), uuid.New(),
		domain.ScopeType("garbage"), uuid.New())
	if err == nil {
		t.Fatal("garbage scope_type must be rejected")
	}
	if ge, ok := errors.AsGGIDError(err); !ok || ge.Code != errors.ErrInvalidArgument {
		t.Fatalf("must map to ErrInvalidArgument, got %v", err)
	}
}
