package server

// (#717 R75 sa-41 F1) regression pins: the three identity fabricated-action
// faces (shadow key rotation + settings JWKS rotate + settings SIEM test)
// must answer 501 instead of fabricated success - the real, repo-backed
// key rotation lives in the auth service (#53 canon).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFabricatedRotationTwins_501_R717(t *testing.T) {
	s := &HTTPHandler{}

	// POST /api/v1/admin/keys/rotate (identity shadow twin)
	// (#911 R42) gated on platform:admin like the other /api/v1/admin/
	// mutating stubs - set the scope to reach the 501 assertion.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/keys/rotate", strings.NewReader(`{"key_type":"jwt-signing"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	rr := httptest.NewRecorder()
	s.handleKeyRotation(rr, req)
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("handleKeyRotation: want 501, got %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "auth service") {
		t.Fatalf("handleKeyRotation: 501 body should point at the auth service, got %s", rr.Body.String())
	}
	// Method gate still applies (with scope set).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/keys/rotate", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	s.handleKeyRotation(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("handleKeyRotation GET: want 405, got %d", rr.Code)
	}

	// POST /api/v1/settings/jwks/rotate
	rr = httptest.NewRecorder()
	s.handleSettingsJWKSRotate(rr, httptest.NewRequest(http.MethodPost, "/api/v1/settings/jwks/rotate", nil))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("handleSettingsJWKSRotate: want 501, got %d body=%s", rr.Code, rr.Body.String())
	}

	// POST /api/v1/settings/siem/test
	rr = httptest.NewRecorder()
	s.handleSettingsSIEMTest(rr, httptest.NewRequest(http.MethodPost, "/api/v1/settings/siem/test", nil))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("handleSettingsSIEMTest: want 501, got %d body=%s", rr.Code, rr.Body.String())
	}
}
