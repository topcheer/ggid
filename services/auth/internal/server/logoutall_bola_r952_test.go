package server

// (#952 R56) logout-all self-or-admin nail: the handler had ZERO gate -
// any tenant user could revoke every session and refresh token of any
// tenant peer (incl. admins) by posting their user_id. The fix mirrors the
// gated sibling session_invalidation_handler.go (same revocation
// capability): caller must be the target or hold an admin scope.
//
// Discriminators: the 403 legs return BEFORE h.authSvc.LogoutAll, so a
// zero-value Handler suffices. The pass legs (self / admin) reach
// LogoutAll, whose nil session service panics - recovered here as PROOF
// the gate opened (the #945 unreachable-pool pattern, panic variant).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
)

func r952LogoutReq(callerHeader, target, scopes string) *http.Request {
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout-all",
		strings.NewReader(`{"user_id":"`+target+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	if callerHeader != "" {
		req.Header.Set("X-User-ID", callerHeader)
	}
	return req.WithContext(tenant.WithContext(req.Context(), &tenant.Context{TenantID: tid}))
}

func r952Handler() *Handler {
	return &Handler{authSvc: service.NewAuthService(&conf.Config{}, nil, nil, nil, nil, nil, service.NewRateLimiter(nil), nil, nil)}
}

// TestLogoutAll_OtherUserNoAdmin403_R952: the core BOLA leg - a non-admin
// posting someone else's user_id must 403 BEFORE any revocation runs.
func TestLogoutAll_OtherUserNoAdmin403_R952(t *testing.T) {
	h := r952Handler()
	target := uuid.New().String()
	w := httptest.NewRecorder()
	h.logoutAll(w, r952LogoutReq("11111111-1111-1111-1111-111111111111", target, "users:read"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin logging out another user must 403, got %d body=%s", w.Code, w.Body.String())
	}
}

// TestLogoutAll_MissingCallerNoAdmin403_R952: absent X-User-ID must also
// fail closed (string compare against "" never matches a real target).
func TestLogoutAll_MissingCallerNoAdmin403_R952(t *testing.T) {
	h := r952Handler()
	w := httptest.NewRecorder()
	h.logoutAll(w, r952LogoutReq("", uuid.New().String(), "users:read"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing caller without admin scope must 403, got %d body=%s", w.Code, w.Body.String())
	}
}

// r952MustPassGate: run logoutAll expecting the guard to open - reaching
// LogoutAll panics on the nil session service; survival + non-403 also
// counts (in case the zero service ever grows a nil-safe error path).
func r952MustPassGate(t *testing.T, h *Handler, req *http.Request) {
	t.Helper()
	panicked := false
	w := httptest.NewRecorder()
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
			}
		}()
		h.logoutAll(w, req)
	}()
	if w.Code == http.StatusForbidden {
		t.Fatalf("gate must open for this caller, got 403 body=%s", w.Body.String())
	}
	if !panicked && w.Code != http.StatusOK {
		t.Fatalf("unexpected outcome: neither gate-open panic nor success, code=%d", w.Code)
	}
}

// TestLogoutAll_SelfPassesGate_R952: caller == target opens the gate.
func TestLogoutAll_SelfPassesGate_R952(t *testing.T) {
	self := uuid.New().String()
	r952MustPassGate(t, r952Handler(), r952LogoutReq(self, self, "users:read"))
}

// TestLogoutAll_AdminPassesGate_R952: admin scope opens the gate for any
// target (the sibling's contract).
func TestLogoutAll_AdminPassesGate_R952(t *testing.T) {
	r952MustPassGate(t, r952Handler(),
		r952LogoutReq("11111111-1111-1111-1111-111111111111", uuid.New().String(), "platform:admin"))
}
