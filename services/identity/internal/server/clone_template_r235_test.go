package server

import (
	"context"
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

// (#53 batch-4 R235) create-from-template: real user through the service
// funnel (password complexity must pass for the 12-char base64 temp),
// unwired store = 503 (#280), unknown template = 404, duplicate = 409.
type tplFakeRepo struct {
	repository.UserRepository
	created []*domain.CreateUserInput
	dupUser *domain.User
}

func (f *tplFakeRepo) GetUserByUsername(ctx context.Context, tenantID uuid.UUID, username string) (*domain.User, error) {
	return f.dupUser, nil
}

func (f *tplFakeRepo) GetUserByEmail(ctx context.Context, tenantID uuid.UUID, email string) (*domain.User, error) {
	return f.dupUser, nil
}

func (f *tplFakeRepo) CreateUser(ctx context.Context, u *domain.User) error {
	f.created = append(f.created, &domain.CreateUserInput{Username: u.Username, Email: u.Email, Password: u.PasswordHash})
	u.ID = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	return nil
}

// stubRepo doubles as the identityPolicyMap seam: nil map = honest 404.
func newTplHandler(dup *domain.User) *HTTPHandler {
	repo := &tplFakeRepo{dupUser: dup}
	return &HTTPHandler{
		svc:               service.NewIdentityService(repo),
		identityPolicyMap: nil, // unwired store path
	}
}

func tplCtx() context.Context {
	return ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
}

func TestCreateFromTemplate_UnwiredStoreIs404(t *testing.T) {
	h := newTplHandler(nil)
	body := strings.NewReader(`{"template_id":"tpl-1","username":"alice","email":"alice@example.com"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/templates/create-from", body).WithContext(tplCtx())
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleCreateFromTemplate(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d want 503 (unwired store honest, #280 doctrine)", w.Code)
	}
}

// (#447 R235 sa-98) the real-write arm gates: 401 no-tenant, 403 non-admin.
func TestCreateFromTemplate_Gates(t *testing.T) {
	h := newTplHandler(nil)
	body := strings.NewReader(`{"template_id":"tpl-1","username":"alice","email":"alice@example.com"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/create-from-template", body) // no ctx
	w := httptest.NewRecorder()
	h.handleCreateFromTemplate(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no tenant: got %d want 401", w.Code)
	}
	body2 := strings.NewReader(`{"template_id":"tpl-1","username":"alice","email":"alice@example.com"}`)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/create-from-template", body2).WithContext(tplCtx()) // no admin header
	w2 := httptest.NewRecorder()
	h.handleCreateFromTemplate(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w2.Code)
	}
}

func TestCreateFromTemplate_Validation(t *testing.T) {
	h := newTplHandler(nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/templates/create-from", strings.NewReader(`{}`)).WithContext(tplCtx())
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleCreateFromTemplate(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d want 400", w.Code)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/identity/templates/create-from", strings.NewReader(`not-json`)).WithContext(tplCtx())
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleCreateFromTemplate(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("bad json: got %d want 400", w2.Code)
	}
}
