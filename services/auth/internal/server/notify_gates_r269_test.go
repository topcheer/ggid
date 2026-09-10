package server

// (#479 R269) pins: risk-notify and login-notify (both arms) receivers are
// platform-only - cross-user surfaces with zero tenant attribution
// (#458 discipline); sibling breach-notify got its admin gate in R9, these
// two arms were missed until R269.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRiskNotify_PlatformOnlyGate(t *testing.T) {
	h := &Handler{}
	body := `{"user_id":"` + uuid.New().String() + `","event_type":"new_device","channel":"email"}`

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/risk-notify", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleRiskNotify(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("tenant:admin: got %d want 403", w.Code)
	}

	reqN := httptest.NewRequest(http.MethodPost, "/api/v1/auth/risk-notify", nil)
	wN := httptest.NewRecorder()
	h.handleRiskNotify(wN, reqN)
	if wN.Code != http.StatusForbidden {
		t.Errorf("no scopes: got %d want 403", wN.Code)
	}

	reqP := httptest.NewRequest(http.MethodPost, "/api/v1/auth/risk-notify", strings.NewReader(body))
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleRiskNotify(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Errorf("platform:admin: must pass the gate, got 403")
	}
}

func TestLoginNotify_PlatformOnlyGate(t *testing.T) {
	h := &Handler{}
	uid := uuid.New().String()

	// GET config for an arbitrary user_id (was a real cross-user read).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-notify/config?user_id="+uid, nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleLoginNotify(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("GET tenant:admin: got %d want 403", w.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-notify/config?user_id="+uid, nil)
	w2 := httptest.NewRecorder()
	h.handleLoginNotify(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("GET no scopes: got %d want 403", w2.Code)
	}

	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login-notify/config", strings.NewReader(`{"user_id":"`+uid+`","notify":true}`))
	wPost := httptest.NewRecorder()
	h.handleLoginNotify(wPost, reqPost)
	if wPost.Code != http.StatusForbidden {
		t.Errorf("POST no scopes: got %d want 403", wPost.Code)
	}

	reqP := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-notify/config?user_id="+uid, nil)
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleLoginNotify(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Errorf("GET platform:admin: must pass the gate, got 403")
	}
}
