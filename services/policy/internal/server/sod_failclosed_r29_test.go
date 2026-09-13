package httpserver

// (#586 R29) SoD used to fail OPEN on DB errors (log "skipping SoD check"
// then allow): a prohibited combo was grantable during pool saturation with
// a 200. Pins via the sodLoadCurrentRoles seam: error -> 503 zero-assign;
// in-memory rule conflict -> 403; clean -> passes through to 200/404 family.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

func sod586Server(role *domain.Role, userInTenant bool) (*HTTPServer, *f575UserRoleRepo) {
	ur := &f575UserRoleRepo{}
	return NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, ur),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: userInTenant}),
		nil,
	), ur
}

func withSodSeam(t *testing.T, fn func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error)) {
	t.Helper()
	orig := sodLoadCurrentRoles
	sodLoadCurrentRoles = fn
	t.Cleanup(func() { sodLoadCurrentRoles = orig })
}

func TestSOD_FailClosedOnLookupError(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := sod586Server(role, true)
	withSodSeam(t, func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error) {
		return nil, errors.New("pool saturated")
	})

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("SoD lookup error must 503 fail-closed, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no write on SoD unavailability, got %d", ur.assigns)
	}
}

func TestSOD_ConflictStillBlocks(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := sod586Server(role, true)
	withSodSeam(t, func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error) {
		return []string{"admin"}, nil
	})

	rr := httptest.NewRecorder()
	// role key auditor conflicts with admin in the built-in rule set
	role.Key = "auditor"
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("in-memory rule conflict must 403, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no write on SoD violation, got %d", ur.assigns)
	}
}

func TestSOD_CleanLookupPassesThrough(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := sod586Server(role, true)
	withSodSeam(t, func(context.Context, *HTTPServer, uuid.UUID, uuid.UUID) ([]string, error) {
		return []string{"some-other-role"}, nil
	})

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, assign575Req(tenant, roleID, userID))
	if rr.Code != http.StatusOK {
		t.Fatalf("clean SoD must proceed to assign, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 1 {
		t.Fatalf("expected exactly one assign, got %d", ur.assigns)
	}
}

var _ = strings.TrimSpace
