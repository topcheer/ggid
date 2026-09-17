package server

// (#852 R58) companion pin: when the PG-backed ListUsers fails, smart
// search degrades to a 200 with an empty result set (never 5xx, never
// fabricated rows). The slog.Warn added by #852 is observability - this
// test pins the degrade contract itself.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
)

type searchErroringRepo struct {
	repository.UserRepository
}

func (f *searchErroringRepo) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	return nil, context.DeadlineExceeded
}

func TestSmartSearch_DegradesToEmpty200OnRepoError_R852(t *testing.T) {
	tid := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	h := &HTTPHandler{svc: service.NewIdentityService(&searchErroringRepo{})}

	r := httptest.NewRequest(http.MethodGet, "/api/v1/users/smart-search?q=alison", nil)
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))
	w := httptest.NewRecorder()
	h.handleSmartSearch(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("repo error must degrade to 200 (not %d): %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"total":0`) {
		t.Fatalf("degraded response must carry total:0, got: %s", body)
	}
	if strings.Contains(body, `"results":[{`) {
		t.Fatalf("degraded response must not contain fabricated rows, got: %s", body)
	}
}
