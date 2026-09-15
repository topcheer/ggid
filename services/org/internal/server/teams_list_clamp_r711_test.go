package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/service"
)

// (#711 R73 补账 R74) listTeams paging pin: ?page_size used to pass through
// with no upper clamp (999999 straight to teamSvc.List) while the #709 canon
// (?limit + 200 clamp) governed the sibling member faces. This pins the
// clamp, the ?limit-primary precedence, and the legacy ?page_size alias.

// clampCaptureTeamRepo records the paging arguments ListByOrg received.
// Repo signature order is (pageSize, offset) per service.TeamService.List.
type clampCaptureTeamRepo struct {
	teams map[uuid.UUID]*domain.Team

	gotPageSize int
	gotOffset   int
}

func (m *clampCaptureTeamRepo) Create(_ context.Context, team *domain.Team, _ uuid.UUID) error {
	m.teams[team.ID] = team
	return nil
}

func (m *clampCaptureTeamRepo) GetByID(_ context.Context, id uuid.UUID, _ *uuid.UUID) (*domain.Team, error) {
	if t, ok := m.teams[id]; ok {
		return t, nil
	}
	return nil, context.Canceled
}

func (m *clampCaptureTeamRepo) ListByOrg(_ context.Context, _ uuid.UUID, pageSize, offset int, _ *uuid.UUID) ([]*domain.Team, int, error) {
	m.gotPageSize = pageSize
	m.gotOffset = offset
	out := make([]*domain.Team, 0, len(m.teams))
	for _, t := range m.teams {
		out = append(out, t)
	}
	return out, len(out), nil
}

func (m *clampCaptureTeamRepo) Update(_ context.Context, team *domain.Team, _ uuid.UUID) error {
	m.teams[team.ID] = team
	return nil
}

func (m *clampCaptureTeamRepo) Delete(_ context.Context, id uuid.UUID, _ uuid.UUID) error {
	delete(m.teams, id)
	return nil
}

func newClampTestServer(repo *clampCaptureTeamRepo) *http.ServeMux {
	testOrgID := uuid.MustParse("550e8400-e29b-41d4-a716-446655440001")
	orgTenant := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	orgs := map[uuid.UUID]*domain.Organization{
		testOrgID: {ID: testOrgID, Name: "Clamp Org", TenantID: orgTenant},
	}
	s := NewHTTPServer(
		service.NewOrgService(&mockOrgRepo{orgs: orgs}),
		service.NewDeptService(&mockDeptRepo{depts: make(map[uuid.UUID]*domain.Department)}),
		service.NewTeamService(repo),
		service.NewMembershipService(&mockMemberRepo{members: make(map[uuid.UUID]*domain.Membership)}),
		service.NewTenantService(&mockTenantRepo{tenants: make(map[uuid.UUID]*domain.Tenant)}),
		"",
	)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	return mux
}

func TestListTeams_PagingClampAndAlias_R711(t *testing.T) {
	const orgQ = "org_id=550e8400-e29b-41d4-a716-446655440001"

	cases := []struct {
		name         string
		query        string
		wantPageSize int
		wantOffset   int
	}{
		{"page_size 999999 clamped to 200 (#711)", orgQ + "&page_size=999999", 200, 0},
		{"limit primary beats page_size alias", orgQ + "&limit=150&page_size=999999", 150, 0},
		{"page_size alias honored when limit absent", orgQ + "&page_size=120", 120, 0},
		{"default limit 50", orgQ, 50, 0},
		{"page read through", orgQ + "&page=3&limit=25", 25, 50},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &clampCaptureTeamRepo{teams: make(map[uuid.UUID]*domain.Team)}
			mux := newClampTestServer(repo)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/teams?"+tc.query, nil)
			req.Header.Set("X-Tenant-ID", testTenantID)
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)

			if rr.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/teams?%s: want 200, got %d body=%s", tc.query, rr.Code, rr.Body.String())
			}
			if repo.gotPageSize != tc.wantPageSize {
				t.Errorf("pageSize: want %d, got %d", tc.wantPageSize, repo.gotPageSize)
			}
			if repo.gotOffset != tc.wantOffset {
				t.Errorf("offset: want %d, got %d", tc.wantOffset, repo.gotOffset)
			}
		})
	}
}
