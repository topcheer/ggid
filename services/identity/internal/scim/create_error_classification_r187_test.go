package scim

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
)

// (#380 R187 sa-129/sa-130) SCIM POST /Users used to collapse svc==nil AND
// every CreateUser error into 409+uniqueness ("user already exists or
// service unavailable"), so provisioning engines treated transient DB
// failures as name-taken and never retried (RFC 7644 reserves 409 for
// duplicates). The classification contract: AlreadyExists -> 409,
// everything else -> 500, svc==nil -> 503.

type scimCreateRepo struct {
	repository.UserRepository // embed: only the CreateUser path is exercised
	existingUser              *domain.User
	createErr                 error
}

func (f *scimCreateRepo) GetUserByUsername(_ context.Context, _ uuid.UUID, _ string) (*domain.User, error) {
	return f.existingUser, nil
}

func (f *scimCreateRepo) GetUserByEmail(_ context.Context, _ uuid.UUID, _ string) (*domain.User, error) {
	return nil, nil
}

func (f *scimCreateRepo) CreateUser(_ context.Context, _ *domain.User) error {
	return f.createErr
}

func scimCreateRequest(t *testing.T) *http.Request {
	t.Helper()
	body := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"scim-user","name":{"givenName":"S","familyName":"U"}}`
	req := httptest.NewRequest(http.MethodPost, "/scim/v2/Users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/scim+json")
	tenantID := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	return req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	}))
}

func TestSCIMCreateUser_ErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		svc  *service.IdentityService
		want int
	}{
		{"svc nil -> 503 not 409", nil, http.StatusServiceUnavailable},
		{"duplicate -> 409 uniqueness", service.NewIdentityService(&scimCreateRepo{existingUser: &domain.User{ID: uuid.New()}}), http.StatusConflict},
		{"internal error -> 500 not 409", service.NewIdentityService(&scimCreateRepo{createErr: errors.New("db connection reset")}), http.StatusInternalServerError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := NewHandler(c.svc)
			w := httptest.NewRecorder()
			req := scimCreateRequest(t)
			h.createUser(req.Context(), w, req)
			if w.Code != c.want {
				t.Fatalf("got %d, want %d (body: %s)", w.Code, c.want, w.Body.String())
			}
			if c.want == http.StatusConflict && !strings.Contains(w.Body.String(), "uniqueness") {
				t.Fatalf("409 must carry scimType uniqueness, body: %s", w.Body.String())
			}
			if c.want != http.StatusConflict && strings.Contains(w.Body.String(), "uniqueness") {
				t.Fatalf("non-409 must NOT claim uniqueness, body: %s", w.Body.String())
			}
		})
	}
}
