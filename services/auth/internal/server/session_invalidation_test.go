package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
)

func TestInvalidateSessions_InvalidReason(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000",
		strings.NewReader(`{"reason":"bad_reason"}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid reason, got %d", w.Code)
	}
}

func TestInvalidateSessions_MissingUserID(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/",
		strings.NewReader(`{"reason":"password_change"}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing user_id, got %d", w.Code)
	}
}

func TestInvalidateSessions_NoRevocationMgr(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000",
		strings.NewReader(`{"reason":"password_change"}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "queued") {
		t.Errorf("expected 'queued' status when revocationMgr is nil, got: %s", body)
	}
}

func TestInvalidateSessions_WrongMethod(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000", nil)
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", w.Code)
	}
}

func TestInvalidateSessions_BadUserID(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/not-a-uuid",
		strings.NewReader(`{"reason":"password_change"}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for bad user_id, got %d", w.Code)
	}
}

func TestInvalidateSessions_BadTenantID(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000",
		strings.NewReader(`{"reason":"password_change"}`))
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for bad tenant ID, got %d", w.Code)
	}
}

func TestInvalidateSessions_DefaultReason(t *testing.T) {
	// When reason is omitted, should default to "admin_action"
	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000",
		strings.NewReader(`{}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-User-ID", "550e8400-e29b-41d4-a716-446655440000")
	w := httptest.NewRecorder()

	h := &Handler{}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

// invSessionRepo / invRefreshRepo: single-interface fakes for the 503 path.
type invSessionRepo struct {
	service.SessionRepo
}

func (f *invSessionRepo) ListActiveJTIForUser(ctx context.Context, tenantID, userID uuid.UUID) ([]domain.SessionJTI, error) {
	return nil, nil
}

func (f *invSessionRepo) RevokeAllForUser(ctx context.Context, tenantID, userID, exceptSessionID uuid.UUID) error {
	return errors.New("db down")
}

type invRefreshRepo struct {
	service.RefreshTokenRepo
}

func (f *invRefreshRepo) RevokeAllForUser(ctx context.Context, tenantID, userID uuid.UUID) error {
	return errors.New("db down")
}

// (#187 R74) total revocation failure must answer 503, not 200 - the old
// 200-{partial} response let incident-response callers believe containment
// succeeded while sessions+refresh all stayed alive.
func TestInvalidateSessions_TotalFailure503(t *testing.T) {
	mgr := service.NewSessionRevocationManager(&invSessionRepo{}, &invRefreshRepo{}, ggidauth.NewJTIBlocklist(nil), nil, nil)

	req := httptest.NewRequest("POST", "/api/v1/auth/invalidate-sessions/550e8400-e29b-41d4-a716-446655440000",
		strings.NewReader(`{"reason":"password_change"}`))
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440001")
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()

	h := &Handler{revocationMgr: mgr}
	h.handleInvalidateSessions(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 on total revocation failure, got %d (body: %s)", w.Code, w.Body.String())
	}
}
