package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
)

// searchFakeRepo captures the ListUsers filter to prove the search
// predicate is pushed down to SQL instead of pulling the full corpus.
type searchFakeRepo struct {
	repository.UserRepository
	captured *domain.ListUsersFilter
	users    []*domain.User
}

func (f *searchFakeRepo) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	cp := *filter
	f.captured = &cp
	return &domain.ListUsersResult{Users: f.users, Total: len(f.users)}, nil
}

// (#503 R291) smart-search must send the query DOWN to the repo (Search +
// one bounded page), not page the whole user corpus into Go. It also
// ranks: exact username above display-name contains, and reports the
// match count as total.
func TestSmartSearch_PushesPredicateDown(t *testing.T) {
	tid := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	repo := &searchFakeRepo{users: []*domain.User{
		{ID: uuid.New(), Username: "alison", Email: "alison@example.com", DisplayName: "Alison", Status: domain.UserStatusActive},
		{ID: uuid.New(), Username: "bob", Email: "bob@example.com", DisplayName: "Alison Friend", Status: domain.UserStatusActive},
	}}
	h := &HTTPHandler{svc: service.NewIdentityService(repo)}

	r := httptest.NewRequest(http.MethodGet, "/api/v1/users/smart-search?q=alison&limit=10", nil)
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))
	w := httptest.NewRecorder()
	h.handleSmartSearch(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if repo.captured == nil {
		t.Fatal("repo.ListUsers never called - search did not reach the store")
	}
	if repo.captured.Search != "alison" {
		t.Errorf("expected Search predicate pushed down as 'alison', got %q", repo.captured.Search)
	}
	if repo.captured.PageSize != 100 {
		t.Errorf("expected single bounded candidate page (PageSize 100), got %d", repo.captured.PageSize)
	}

	var resp struct {
		Results []struct {
			Username  string  `json:"username"`
			MatchType string  `json:"match_type"`
			Score     float64 `json:"score"`
		} `json:"results"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad response body: %v", err)
	}
	if len(resp.Results) != 2 || resp.Total != 2 {
		t.Fatalf("expected 2 scored results with total=2, got %d results total=%d", len(resp.Results), resp.Total)
	}
	if resp.Results[0].Username != "alison" || resp.Results[0].MatchType != "username_exact" {
		t.Errorf("expected exact username ranked first, got %+v", resp.Results[0])
	}
	if resp.Results[1].MatchType != "name_contains" {
		t.Errorf("expected display_name match typed name_contains, got %q", resp.Results[1].MatchType)
	}
}
