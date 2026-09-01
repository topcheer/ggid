package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
)

func TestExportUsers_InvalidFormat(t *testing.T) {
	h := &HTTPHandler{}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/export?format=xml", nil)
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestExportUsers_MethodNotAllowed(t *testing.T) {
	h := &HTTPHandler{}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/export", nil)
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rr.Code)
	}
}

func TestExportUsers_MissingTenant(t *testing.T) {
	h := &HTTPHandler{}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/export?format=csv", nil)
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

// exportFakeRepo pages through a synthetic tenant on ListUsers only; all
// other UserRepository methods stay nil (embedding) - the export handler
// touches nothing else.
type exportFakeRepo struct {
	repository.UserRepository
	total int
	calls []int // PageSize per call
}

func (f *exportFakeRepo) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	f.calls = append(f.calls, filter.PageSize)
	start := filter.Offset
	if start > f.total {
		start = f.total
	}
	end := start + filter.PageSize
	if end > f.total {
		end = f.total
	}
	users := make([]*domain.User, 0, end-start)
	for i := start; i < end; i++ {
		users = append(users, &domain.User{
			ID: uuid.New(), Username: fmt.Sprintf("u%04d", i),
			Status: domain.UserStatusActive, CreatedAt: time.Now().UTC(),
		})
	}
	res := &domain.ListUsersResult{Users: users, Total: f.total}
	if end < f.total {
		res.NextOffset = end
	}
	return res, nil
}

// (#184 R72) 250 users must be exported in full: the old single
// PageSize=10000 request was clamped by pg_repo's >100 guard to the DEFAULT
// 20 - the export silently dropped everyone past row 20.
func TestExportUsers_PagesThroughRepoCap(t *testing.T) {
	repo := &exportFakeRepo{total: 250}
	svc := service.NewIdentityService(repo)
	h := &HTTPHandler{svc: svc}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/export?format=csv", nil)
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	lines := strings.Split(strings.TrimSpace(rr.Body.String()), "\n")
	if len(lines) != 251 { // header + 250 users
		t.Errorf("expected 251 CSV lines, got %d - export truncated", len(lines))
	}
	// 3 pages: 100 + 100 + 50 (NextOffset empty on the last).
	if len(repo.calls) != 3 {
		t.Errorf("expected 3 paged ListUsers calls, got %d (%v)", len(repo.calls), repo.calls)
	}
	for _, ps := range repo.calls {
		if ps > 100 {
			t.Errorf("page size %d exceeds repo clamp", ps)
		}
	}
}
