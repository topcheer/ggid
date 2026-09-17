package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/repository"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
)

// (#835 R55) bulk-remove must mirror the bulk-add contract: per-item errors
// for invalid UUIDs / non-members, a 1000-item cap, and membership verified
// by a tenant+org scoped ANY() query instead of a single truncated List page.

const r835Tenant = "550e8400-e29b-41d4-a716-446655440000"

type r835Repo struct {
	mockMemberRepo
	failMatch  bool
	failRemove bool
}

func (m *r835Repo) MatchMemberUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) ([]uuid.UUID, error) {
	if m.failMatch {
		return nil, fmt.Errorf("store down")
	}
	return m.mockMemberRepo.MatchMemberUserIDs(ctx, tenantID, orgID, userIDs)
}

func (m *r835Repo) RemoveByOrgUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) (int64, error) {
	if m.failRemove {
		return 0, fmt.Errorf("store down")
	}
	return m.mockMemberRepo.RemoveByOrgUserIDs(ctx, tenantID, orgID, userIDs)
}

// bulk-remove must never page-match via List again (the #835 truncation
// root cause); any List call inside this contract test is a regression.
func (m *r835Repo) List(_ context.Context, _ repository.ListMembersFilter, _, _ int) ([]*domain.Membership, error) {
	panic("bulk-remove must not page-match via List (#835 R55)")
}

func newR835Server(repo *r835Repo, members ...*domain.Membership) *http.ServeMux {
	tid := uuid.MustParse(r835Tenant)
	orgID := uuid.MustParse("550e8400-e29b-41d4-a716-446655440001")
	repo.members = make(map[uuid.UUID]*domain.Membership)
	for _, mem := range members {
		repo.members[mem.ID] = mem
	}
	orgs := map[uuid.UUID]*domain.Organization{
		orgID: {ID: orgID, Name: "R835 Org", TenantID: tid},
	}
	mux := http.NewServeMux()
	NewHTTPServer(
		service.NewOrgService(&mockOrgRepo{orgs: orgs}),
		service.NewDeptService(&mockDeptRepo{depts: make(map[uuid.UUID]*domain.Department)}),
		service.NewTeamService(&mockTeamRepo{teams: make(map[uuid.UUID]*domain.Team)}),
		service.NewMembershipService(repo),
		service.NewTenantService(&mockTenantRepo{tenants: make(map[uuid.UUID]*domain.Tenant)}),
		"", // no NATS in tests (#543 W5 R314)
	).RegisterRoutes(mux)
	return mux
}

func r835OrgID() uuid.UUID {
	return uuid.MustParse("550e8400-e29b-41d4-a716-446655440001")
}

func r835Request(t *testing.T, mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/orgs/"+r835OrgID().String()+"/members/bulk-remove",
		strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", r835Tenant)
	req.Header.Set("X-Scopes", "tenant:admin")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestBulkRemove_PerItemErrors_R835(t *testing.T) {
	tid := uuid.MustParse(r835Tenant)
	userA := uuid.New()
	memA := &domain.Membership{
		ID: uuid.New(), TenantID: tid, OrgID: r835OrgID(),
		UserID: userA, Status: domain.MembershipActive,
	}
	nonMember := uuid.New()
	repo := &r835Repo{}
	mux := newR835Server(repo, memA)

	body := fmt.Sprintf(`{"user_ids":["%s","not-a-uuid","%s"]}`, userA, nonMember)
	rr := r835Request(t, mux, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200, body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Status         string           `json:"status"`
		Removed        int              `json:"removed"`
		Failed         int              `json:"failed"`
		Errors         []map[string]any `json:"errors"`
		TotalRequested int              `json:"total_requested"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Status != "completed" || resp.Removed != 1 || resp.Failed != 2 {
		t.Fatalf("contract: got status=%q removed=%d failed=%d, want completed/1/2 (%s)",
			resp.Status, resp.Removed, resp.Failed, rr.Body.String())
	}
	if resp.TotalRequested != 3 {
		t.Fatalf("total_requested: got %d want 3", resp.TotalRequested)
	}
	byID := map[string]string{}
	for _, e := range resp.Errors {
		byID[fmt.Sprint(e["user_id"])] = fmt.Sprint(e["error"])
	}
	if byID["not-a-uuid"] != "invalid UUID" {
		t.Fatalf("invalid UUID must be reported per-item, errors=%v", resp.Errors)
	}
	if byID[nonMember.String()] != "not a member" {
		t.Fatalf("non-member must be reported per-item, errors=%v", resp.Errors)
	}
	if memA.Status != domain.MembershipRemoved {
		t.Fatalf("member A must be soft-removed, status=%q", memA.Status)
	}
}

func TestBulkRemove_Cap1000_R835(t *testing.T) {
	repo := &r835Repo{}
	mux := newR835Server(repo)
	ids := make([]string, 1001)
	one := uuid.New().String()
	for i := range ids {
		ids[i] = one
	}
	body := `{"user_ids":["` + strings.Join(ids, `","`) + `"]}`
	rr := r835Request(t, mux, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("cap: got %d want 400 (mirror bulk-add #494 cap), body=%s", rr.Code, rr.Body.String())
	}
}

func TestBulkRemove_StoreFailureNotSwallowed_R835(t *testing.T) {
	userA := uuid.New()
	tid := uuid.MustParse(r835Tenant)
	memA := &domain.Membership{
		ID: uuid.New(), TenantID: tid, OrgID: r835OrgID(),
		UserID: userA, Status: domain.MembershipActive,
	}

	repo := &r835Repo{failMatch: true}
	mux := newR835Server(repo, memA)
	rr := r835Request(t, mux, fmt.Sprintf(`{"user_ids":["%s"]}`, userA))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("match failure: got %d want 500 (#622 R42 no fabricated empty match)", rr.Code)
	}

	repo = &r835Repo{failRemove: true}
	mux = newR835Server(repo, memA)
	rr = r835Request(t, mux, fmt.Sprintf(`{"user_ids":["%s"]}`, userA))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("remove failure: got %d want 500 (#549 R316 no 200 on wholesale failure)", rr.Code)
	}
}

func TestBulkRemove_NoListPageMatching_R835(t *testing.T) {
	// Membership beyond the old List(1,1000) page must still be removable:
	// the ANY() match has no page ceiling. The r835Repo.List panics, so just
	// reaching a 200 with a matched member proves no List-page matching ran.
	tid := uuid.MustParse(r835Tenant)
	userFar := uuid.New()
	memFar := &domain.Membership{
		ID: uuid.New(), TenantID: tid, OrgID: r835OrgID(),
		UserID: userFar, Status: domain.MembershipActive,
	}
	repo := &r835Repo{}
	mux := newR835Server(repo, memFar)
	rr := r835Request(t, mux, fmt.Sprintf(`{"user_ids":["%s"]}`, userFar))
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200, body=%s", rr.Code, rr.Body.String())
	}
	if memFar.Status != domain.MembershipRemoved {
		t.Fatalf("member past any List page must be removed, status=%q", memFar.Status)
	}
}
