package scim

// (#582 R28 sa-54) SCIM Users startIndex had no upper bound while its HTTP
// and gRPC siblings (user_search_handler.go / clampListBounds, #513 R298)
// cap offset at 100000. A startIndex of 9e9 went raw into SQL OFFSET
// (skip-scan DoS). Pins: query path + .search JSON path both clamp.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
)

// scimCtx carries the tenant the SCIM middleware would have injected.
func scimCtx() context.Context {
	return tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
}

// capStubRepo captures the ListUsersFilter the handler hands down; the
// embedded interface keeps the stub honest against future iface growth
// (unimplemented methods panic loudly instead of silently passing).
type capStubRepo struct {
	repository.UserRepository
	last *domain.ListUsersFilter
}

func (s *capStubRepo) ListUsers(_ context.Context, f *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	cp := *f
	s.last = &cp
	return &domain.ListUsersResult{Users: []*domain.User{}, Total: 0}, nil
}

func newCapHandler() (*Handler, *capStubRepo) {
	stub := &capStubRepo{}
	return NewHandler(service.NewIdentityService(stub)), stub
}

func TestSCIMStartIndexClampedOnQueryPath(t *testing.T) {
	h, stub := newCapHandler()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/scim/v2/Users?startIndex=9000000000", nil)

	h.listUsers(scimCtx(), w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if stub.last == nil {
		t.Fatal("repo ListUsers never reached")
	}
	if stub.last.Offset != 100000 {
		t.Fatalf("startIndex=9e9 must clamp Offset to 100000, got %d", stub.last.Offset)
	}
}

func TestSCIMStartIndexClampedOnSearchPath(t *testing.T) {
	h, stub := newCapHandler()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/scim/v2/Users/.search",
		strings.NewReader(`{"startIndex":9000000000,"count":10}`))
	r.Header.Set("Content-Type", "application/scim+json")

	h.searchUsers(scimCtx(), w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if stub.last == nil {
		t.Fatal("repo ListUsers never reached")
	}
	if stub.last.Offset != 100000 {
		t.Fatalf(".search startIndex=9e9 must clamp Offset to 100000, got %d", stub.last.Offset)
	}
}

// sanity: normal startIndex passes through unclamped (1-based -> offset 0).
func TestSCIMStartIndexNormalUnclamped(t *testing.T) {
	h, stub := newCapHandler()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/scim/v2/Users?startIndex=41", nil)

	h.listUsers(scimCtx(), w, r)

	if stub.last == nil || stub.last.Offset != 40 {
		t.Fatalf("startIndex=41 must pass through as Offset 40, got %+v", stub.last)
	}
	_ = uuid.Nil
}
