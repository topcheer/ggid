package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#546 R315) permission-boundary configuration (authorization-shaping
// config) must require an admin scope like its delegated-admin sibling
// (#88 R39): ungated POST/PUT/GET was mutable via direct cluster access.
func TestPermissionBoundaries_AdminGate_R315(t *testing.T) {
	h := &HTTPServer{}
	body := `{"role":"viewer","max_scopes":["users:read"]}`

	// POST without admin scope -> 403 (was 200 configured).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/permission-boundaries", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.handlePermissionBoundaries(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without admin scope must be 403, got %d (#546 R315)", rr.Code)
	}

	// PUT same.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/policies/permission-boundaries", strings.NewReader(body))
	rr = httptest.NewRecorder()
	h.handlePermissionBoundaries(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("PUT without admin scope must be 403, got %d (#546 R315)", rr.Code)
	}

	// GET list-all without admin scope -> 403 (was 200 list).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/policies/permission-boundaries", nil)
	rr = httptest.NewRecorder()
	h.handlePermissionBoundaries(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("GET without admin scope must be 403, got %d (#546 R315)", rr.Code)
	}

	// With tenant:admin the gate passes (decode proceeds -> 400 on the
	// empty body is fine; the point is 403 no longer fires).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/policies/permission-boundaries", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handlePermissionBoundaries(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("tenant:admin must pass the gate (#546 R315)")
	}
}
