package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// (R186 sa-123/sa-125) sort_by/sort_order were parsed but missing from the
// users-default-list cache guard: a sorted request poisoned
// users:default:<tenant> with the sorted body (and the page-1 window when
// total>50) for the 30s TTL. The guard must skip the cache entirely when
// either sort param is present - guarding on the parsed filter alone misses
// sort_order=asc with empty sort_by.

type usersCacheSortRepo struct {
	repository.UserRepository // embed: only ListUsers is exercised
	gotSortBy                 string
	gotSortDesc               bool
	calls                     int
}

func (r *usersCacheSortRepo) Pool() *pgxpool.Pool { return nil } // batchGetUserRoles guards nil

func (r *usersCacheSortRepo) ListUsers(ctx context.Context, f *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	r.calls++
	r.gotSortBy = f.SortBy
	r.gotSortDesc = f.SortDesc
	u := &domain.User{
		ID:       uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		TenantID: uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		Username: "u1",
	}
	return &domain.ListUsersResult{Users: []*domain.User{u}, Total: 1}, nil
}

func TestUsersListCache_SortSkipsDefaultCache(t *testing.T) {
	tenantID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	cacheKey := "users:default:" + tenantID.String()
	// Reset the shared TTL cache so the test is hermetic.
	globalTTLCache = &ttlCache{entries: make(map[string]*cacheEntry)}

	repo := &usersCacheSortRepo{}
	h := &HTTPHandler{svc: service.NewIdentityService(repo)}
	reqCtx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	})

	// Sorted request: must NOT populate the default cache entry.
	w := httptest.NewRecorder()
	h.listUsers(reqCtx, w, httptest.NewRequest(http.MethodGet, "/api/v1/users?sort_by=email&sort_order=desc", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("sorted request: got %d, want 200", w.Code)
	}
	if repo.gotSortBy != "email" || !repo.gotSortDesc {
		t.Fatalf("sort must flow to the filter: got %q/%v", repo.gotSortBy, repo.gotSortDesc)
	}
	if _, ok := globalTTLCache.Get(cacheKey); ok {
		t.Fatal("sorted request must NOT populate users:default:<tenant>")
	}

	// sort_order alone (empty sort_by) must also skip.
	w2 := httptest.NewRecorder()
	h.listUsers(reqCtx, w2, httptest.NewRequest(http.MethodGet, "/api/v1/users?sort_order=asc", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("sort_order-only request: got %d, want 200", w2.Code)
	}
	if _, ok := globalTTLCache.Get(cacheKey); ok {
		t.Fatal("sort_order-only request must NOT populate users:default:<tenant>")
	}

	// Plain default request must still populate (guard not over-tight) and
	// the NEXT default request must be served from cache (X-Cache: HIT).
	w3 := httptest.NewRecorder()
	h.listUsers(reqCtx, w3, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))
	if w3.Code != http.StatusOK {
		t.Fatalf("default request: got %d, want 200", w3.Code)
	}
	if _, ok := globalTTLCache.Get(cacheKey); !ok {
		t.Fatal("default request must populate users:default:<tenant>")
	}
	callsAfterPopulate := repo.calls
	w4 := httptest.NewRecorder()
	h.listUsers(reqCtx, w4, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))
	if w4.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("second default request must be a cache HIT, got %q", w4.Header().Get("X-Cache"))
	}
	if repo.calls != callsAfterPopulate {
		t.Fatalf("cache HIT must not hit the repo: calls went %d -> %d", callsAfterPopulate, repo.calls)
	}
}
