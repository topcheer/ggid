package server

// (#378 R182) regression: /users/search double-pagination. The handler
// used to parse limit/offset but never push them into ListUsersFilter -
// the repo always ran LIMIT 20 OFFSET 0 while the handler re-sliced the
// 20-row window with corpus-total clamps: page>=2 panicked (slice bounds
// or nil *User past len) and every offset silently returned window-1 data.
// This test wires a REAL service with a fake repo whose fetched window is
// SHORTER than the corpus total (the exact shape the old code panicked on)
// and pins: (1) the page params reach the filter, (2) no panic, (3) the
// fetched window is returned as-is.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
)

type r182SearchRepo struct {
	repository.UserRepository // embed: only ListUsers is exercised
	gotPageSize               int
	gotOffset                 int
}

func (f *r182SearchRepo) ListUsers(_ context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	f.gotPageSize = filter.PageSize
	f.gotOffset = filter.Offset
	// window shorter than total: 2 fetched, 100 in corpus - the shape the
	// old handler sliced out of range on.
	users := []*domain.User{
		{ID: uuid.New(), Username: "u1"},
		{ID: uuid.New(), Username: "u2"},
	}
	return &domain.ListUsersResult{Users: users, Total: 100}, nil
}

func TestUserSearch_PagingFlowsToSQL_NoWindowPanic(t *testing.T) {
	repo := &r182SearchRepo{}
	h := &HTTPHandler{svc: service.NewIdentityService(repo)}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/search?q=a&page=2&page_size=2", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()

	h.handleUserSearch(w, req) // must NOT panic

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if repo.gotPageSize != 2 || repo.gotOffset != 2 {
		t.Fatalf("page params must flow into the filter (SQL paging), got pageSize=%d offset=%d", repo.gotPageSize, repo.gotOffset)
	}
	var body struct {
		Users []map[string]any `json:"users"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Users) != 2 {
		t.Fatalf("expected the fetched window (2 rows) as the page, got %d", len(body.Users))
	}
	if body.Total != 100 {
		t.Fatalf("corpus total must still be reported, got %d", body.Total)
	}
}
