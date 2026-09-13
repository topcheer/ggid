package httpserver

// (#592 R31) listPolicies and listPermissions silently ignored ?page/?page_size
// (hardcoded (1,50)/(1,100)) while the listRoles sibling honors them - clients
// paging past the cap got a silently truncated page 1 with no signal. Pin:
// params reach the repo as limit/offset and the envelope carries the paging
// fields (bare key preserved for backward compat).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"strings"

	"github.com/google/uuid"
)

type r592PermRepo struct{ limit, offset int }

func (m *r592PermRepo) Create(_ context.Context, _ *domain.Permission) error { return nil }
func (m *r592PermRepo) ListByTenant(_ context.Context, _ uuid.UUID, limit, offset int) ([]*domain.Permission, error) {
	m.limit, m.offset = limit, offset
	return nil, nil
}

type r592PolicyRepo struct {
	service.PolicyRepo // nil-embed: only ListByTenant is exercised
	limit, offset      int
}

func (m *r592PolicyRepo) ListByTenant(_ context.Context, _ uuid.UUID, limit, offset int) ([]*domain.Policy, error) {
	m.limit, m.offset = limit, offset
	return nil, nil
}

func TestListPermissions_HonorsPaginationParams(t *testing.T) {
	perm := &r592PermRepo{}
	s := NewHTTPServer(service.NewRoleService(nil, perm, nil), nil, nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/permissions?page=3&page_size=25", nil)
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	req.Header.Set("X-Scopes", "platform:admin")
	s.listPermissions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	// page=3,page_size=25 -> limit 25, offset 50
	if perm.limit != 25 || perm.offset != 50 {
		t.Fatalf("params must reach the repo, got limit=%d offset=%d", perm.limit, perm.offset)
	}
	for _, key := range []string{"total", "page", "page_size", "next_offset", "has_more", "permissions"} {
		if !strings.Contains(w.Body.String(), key) {
			t.Fatalf("envelope must carry %q, body: %s", key, w.Body.String())
		}
	}
}

func TestListPolicies_HonorsPaginationParams(t *testing.T) {
	pol := &r592PolicyRepo{}
	s := NewHTTPServer(nil, service.NewPolicyService(pol), nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies?page=2&page_size=10", nil)
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	req.Header.Set("X-Scopes", "tenant:admin")
	s.listPolicies(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if pol.limit != 10 || pol.offset != 10 {
		t.Fatalf("params must reach the repo, got limit=%d offset=%d", pol.limit, pol.offset)
	}
	for _, key := range []string{"total", "page", "page_size", "next_offset", "has_more", "policies"} {
		if !strings.Contains(w.Body.String(), key) {
			t.Fatalf("envelope must carry %q, body: %s", key, w.Body.String())
		}
	}
}

func strings592(body, key string) bool {
	for i := 0; i+len(key) <= len(body); i++ {
		if body[i:i+len(key)] == key {
			return true
		}
	}
	return false
}
