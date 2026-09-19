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

// (#827 R40) export pages by keyset cursor, not OFFSET: every page after
// the first must start strictly after the previous page's last row, with
// Offset left at zero. The repo's OFFSET path (and its per-page count(*))
// is bypassed entirely.
type r827ExportRepo struct {
	repository.UserRepository // embed: only ListUsers is called
	calls                     []domain.ListUsersFilter
	pages                     []*domain.ListUsersResult
}

func (m *r827ExportRepo) ListUsers(_ context.Context, f *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	m.calls = append(m.calls, *f)
	if len(m.calls) > len(m.pages) {
		return &domain.ListUsersResult{}, nil
	}
	return m.pages[len(m.calls)-1], nil
}

func TestExportUsers_KeysetCursorPaging_R827(t *testing.T) {
	t1 := time.Now().Add(-2 * time.Hour).UTC()
	t2 := t1.Add(time.Minute)
	u1 := &domain.User{ID: uuid.New(), Username: "u1", Email: "a@x.io", CreatedAt: t1, Status: domain.UserStatusActive}
	u2 := &domain.User{ID: uuid.New(), Username: "u2", Email: "b@x.io", CreatedAt: t2, Status: domain.UserStatusActive}
	repo := &r827ExportRepo{pages: []*domain.ListUsersResult{
		{Users: []*domain.User{u1}, NextOffset: 100},
		{Users: []*domain.User{u2}, NextOffset: 100},
		{}, // empty stop page (has-more signal was optimistic)
	}}
	h := &HTTPHandler{svc: service.NewIdentityService(repo)}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/export?format=csv", nil)
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440000")
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if len(repo.calls) != 3 {
		t.Fatalf("expected 3 ListUsers calls (2 pages + empty stop), got %d", len(repo.calls))
	}
	// Page 1: zero cursor, zero offset.
	if repo.calls[0].CursorCreatedAt != nil {
		t.Fatalf("first page must have nil cursor, got %v", repo.calls[0].CursorCreatedAt)
	}
	if repo.calls[0].Offset != 0 {
		t.Fatalf("first page must have Offset==0, got %d", repo.calls[0].Offset)
	}
	// Page 2: cursor == page 1's last row, still no OFFSET.
	if repo.calls[1].CursorCreatedAt == nil || !repo.calls[1].CursorCreatedAt.Equal(u1.CreatedAt) {
		t.Fatalf("page 2 cursor must equal page 1 last CreatedAt, got %v", repo.calls[1].CursorCreatedAt)
	}
	if repo.calls[1].CursorID != u1.ID {
		t.Fatalf("page 2 CursorID must equal page 1 last ID, got %v", repo.calls[1].CursorID)
	}
	if repo.calls[1].Offset != 0 {
		t.Fatalf("keyset paging must never set Offset, got %d", repo.calls[1].Offset)
	}
	// Page 3 advanced past page 2's last row.
	if repo.calls[2].CursorID != u2.ID {
		t.Fatalf("page 3 CursorID must equal page 2 last ID, got %v", repo.calls[2].CursorID)
	}
	// Both rows streamed out exactly once.
	body := rr.Body.String()
	for _, want := range []string{"u1", "a@x.io", "u2", "b@x.io"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
}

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

// exportFakeBase encodes the row index in CreatedAt (base + i minutes) so
// the keyset cursor maps straight back to the resume position (#827 R40).
var exportFakeBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func (f *exportFakeRepo) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	f.calls = append(f.calls, filter.PageSize)
	// (#827 R40) keyset cursor: resume strictly after the cursor row.
	start := 0
	if filter.CursorCreatedAt != nil {
		start = int(filter.CursorCreatedAt.Sub(exportFakeBase)/time.Minute) + 1
	}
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
			Status: domain.UserStatusActive, CreatedAt: exportFakeBase.Add(time.Duration(i) * time.Minute),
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
