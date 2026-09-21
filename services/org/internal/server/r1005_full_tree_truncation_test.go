package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
)

// limitAwareOrgRepo backs ListByTenant with a synthetic tenant-wide org
// count instead of the fixture map, honoring limit/offset the way the SQL
// repo does (LIMIT $2 OFFSET $3).
type limitAwareOrgRepo struct {
	*mockOrgRepo
	total int
}

func (m *limitAwareOrgRepo) ListByTenant(_ context.Context, _ uuid.UUID, limit, offset int) ([]*domain.Organization, error) {
	tenant := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	remaining := m.total - offset
	if remaining < 0 {
		remaining = 0
	}
	if remaining > limit {
		remaining = limit
	}
	orgs := make([]*domain.Organization, 0, remaining)
	for i := 0; i < remaining; i++ {
		orgs = append(orgs, &domain.Organization{
			ID:       uuid.New(),
			TenantID: tenant,
			Name:     "org",
		})
	}
	return orgs, nil
}

func newTruncationTestMux(total int) *http.ServeMux {
	svc := service.NewOrgService(&limitAwareOrgRepo{
		mockOrgRepo: &mockOrgRepo{orgs: make(map[uuid.UUID]*domain.Organization)},
		total:       total,
	})
	srv := NewHTTPServer(
		svc,
		service.NewDeptService(&mockDeptRepo{depts: make(map[uuid.UUID]*domain.Department)}),
		service.NewTeamService(&mockTeamRepo{teams: make(map[uuid.UUID]*domain.Team)}),
		service.NewMembershipService(&mockMemberRepo{members: make(map[uuid.UUID]*domain.Membership)}),
		service.NewTenantService(&mockTenantRepo{tenants: make(map[uuid.UUID]*domain.Tenant)}),
		"",
	)
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	return mux
}

// (#1005 R79) the full-tree endpoint used to cut silently at the 2000-org
// bound: a bigger tenant got a tree with whole subtrees missing and no
// signal. The response now carries truncated=true when the probe row
// (LIMIT 2001) exists.
func TestFullTreeTruncationSignal_R1005(t *testing.T) {
	const treePath = "/api/v1/orgs/tree"

	t.Run("over-bound tenant reports truncated", func(t *testing.T) {
		mux := newTruncationTestMux(2001)
		req := httptest.NewRequest(http.MethodGet, treePath, nil)
		req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		var body struct {
			Count     int  `json:"count"`
			Truncated bool `json:"truncated"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Count != 2000 {
			t.Errorf("expected count clamped to 2000, got %d", body.Count)
		}
		if !body.Truncated {
			t.Error("expected truncated=true for a 2001-org tenant")
		}
	})

	t.Run("under-bound tenant reports complete tree", func(t *testing.T) {
		mux := newTruncationTestMux(5)
		req := httptest.NewRequest(http.MethodGet, treePath, nil)
		req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
		}
		var body struct {
			Count     int  `json:"count"`
			Truncated bool `json:"truncated"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.Count != 5 {
			t.Errorf("expected count 5, got %d", body.Count)
		}
		if body.Truncated {
			t.Error("expected truncated=false for a 5-org tenant")
		}
	})
}
