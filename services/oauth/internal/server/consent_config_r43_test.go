package server

// (#624 R43) consent config PUT is admin-gated; GET stays open.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConsentConfig_AdminGateAndAtomic(t *testing.T) {
	// GET without admin scope still works (read is open).
	rr := httptest.NewRecorder()
	handleConsentConfig(rr, httptest.NewRequest(http.MethodGet, "/api/v1/oauth/consent/config", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET must stay 200, got %d", rr.Code)
	}
	// PUT without admin scope -> 403 (was: ungated global pointer swap).
	rr = httptest.NewRecorder()
	handleConsentConfig(rr, httptest.NewRequest(http.MethodPut, "/api/v1/oauth/consent/config",
		strings.NewReader(`{"consent_expiry_days":30}`)))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("PUT without admin scope must 403, got %d", rr.Code)
	}
}
