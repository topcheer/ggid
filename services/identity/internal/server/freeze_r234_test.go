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
)

// (#53 batch-4 R234) freeze/unfreeze persisted via SetUserStatus: locked on
// freeze, active on unfreeze, 409 semantics, honest 401 without tenant ctx.
type freezeFakeRepo struct {
	repository.UserRepository
	status map[uuid.UUID]domain.UserStatus
	getErr error
}

func (f *freezeFakeRepo) GetUserByID(ctx context.Context, tenantID, id uuid.UUID) (*domain.User, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	st, ok := f.status[id]
	if !ok {
		st = domain.UserStatusActive
	}
	return &domain.User{ID: id, Username: "u", Status: st}, nil
}

func (f *freezeFakeRepo) SetUserStatus(ctx context.Context, tenantID, id uuid.UUID, status domain.UserStatus) (*domain.User, error) {
	f.status[id] = status
	return &domain.User{ID: id, Status: status}, nil
}

func newFreezeHandler() (*HTTPHandler, uuid.UUID) {
	repo := &freezeFakeRepo{status: map[uuid.UUID]domain.UserStatus{}}
	uid := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	return &HTTPHandler{svc: service.NewIdentityService(repo)}, uid
}

func freezeCtx() context.Context {
	return ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
}

// (#447 R235 sa-97) the arm enforces admin scope itself.
func TestFreeze_RequiresAdminScope(t *testing.T) {
	h, uid := newFreezeHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/freeze", nil).WithContext(freezeCtx())
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w.Code)
	}
	// admin passes the gate (409 = reaches status logic on the active user)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/unfreeze", nil).WithContext(freezeCtx())
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w2, req2)
	if w2.Code != http.StatusConflict {
		t.Fatalf("admin unfreeze active: got %d want 409 (gate passed)", w2.Code)
	}
}

func TestFreeze_RequiresTenantContext(t *testing.T) {
	h, uid := newFreezeHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/freeze", nil)
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("got %d want 401", w.Code)
	}
}

func TestFreeze_PersistsLockedAnd409OnDouble(t *testing.T) {
	h, uid := newFreezeHandler()
	// freeze #1: 200, persisted 'locked'
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/freeze", nil).WithContext(freezeCtx())
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("freeze: got %d body=%s", w.Code, w.Body.String())
	}
	if w.Body.String() == "" {
		t.Fatal("empty body")
	}
	// double freeze: 409
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/freeze", nil).WithContext(freezeCtx())
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w2, req2)
	if w2.Code != http.StatusConflict {
		t.Fatalf("double freeze: got %d want 409", w2.Code)
	}
}

func TestUnfreeze_GatesOnLockedAndRestores(t *testing.T) {
	h, uid := newFreezeHandler()
	// unfreeze an active user: 409
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/unfreeze", nil).WithContext(freezeCtx())
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("unfreeze active: got %d want 409", w.Code)
	}
	// freeze then unfreeze: 200 + requires_reauth
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/freeze", nil).WithContext(freezeCtx())
	req2.Header.Set("X-Scopes", "tenant:admin")
	h.handleFreezeUnfreeze(httptest.NewRecorder(), req2)
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/unfreeze", nil).WithContext(freezeCtx())
	req3.Header.Set("X-Scopes", "tenant:admin")
	w3 := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("unfreeze: got %d", w3.Code)
	}
	if !contains(w3.Body.String(), "requires_reauth") {
		t.Fatalf("body=%s", w3.Body.String())
	}
}

func TestFreeze_MalformedUUID(t *testing.T) {
	h, _ := newFreezeHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/not-a-uuid/freeze", nil).WithContext(freezeCtx())
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d want 400", w.Code)
	}
}

func TestFreeze_MethodNotAllowed(t *testing.T) {
	h, uid := newFreezeHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/"+uid.String()+"/freeze", nil).WithContext(freezeCtx())
	w := httptest.NewRecorder()
	h.handleFreezeUnfreeze(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got %d want 405", w.Code)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
