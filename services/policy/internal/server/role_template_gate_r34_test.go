package httpserver

// (#600 R34) apply had zero gates while sibling mutations were double-gated,
// and fabricated {"created":true} with no persistence.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoleTemplateApply_GatedAndHonest(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	body := []byte(`{"template":"admin","role_name":"ops-admin"}`)

	// no admin scope -> 403
	w := httptest.NewRecorder()
	s.handleRoleTemplateApply(w, httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-templates/apply", bytes.NewReader(body)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated apply must 403, got %d", w.Code)
	}
	// admin scope but no tenant -> 403 (fail-closed)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-templates/apply", bytes.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	w = httptest.NewRecorder()
	s.handleRoleTemplateApply(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing tenant must 403, got %d", w.Code)
	}
	// both gates pass -> honest 501, created=false, never fabricated 201
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-templates/apply", bytes.NewReader(body))
	req2.Header.Set("X-Scopes", "tenant:admin")
	req2.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440002")
	w = httptest.NewRecorder()
	s.handleRoleTemplateApply(w, req2)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("gated apply must be honest 501, got %d: %s", w.Code, w.Body.String())
	}
	if bytes.Contains(w.Body.Bytes(), []byte(`"created":true`)) {
		t.Fatal("must never claim creation")
	}
	// GET templates stays honest reference data
	w = httptest.NewRecorder()
	s.handleRoleTemplates(w, httptest.NewRequest(http.MethodGet, "/api/v1/policies/role-templates", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET templates must stay 200, got %d", w.Code)
	}
}

// TestRoleTemplateApply_ScopeSplitFormat pins the comma-separated X-Scopes
// contract (hasAdminScopeAny splits on commas, not spaces).
func TestRoleTemplateApply_ScopeSplitFormat(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-templates/apply",
		bytes.NewReader([]byte(`{"template":"viewer","role_name":"v"}`)))
	req.Header.Set("X-Scopes", "audit:read, tenant:admin, policy:write")
	req.Header.Set("X-Tenant-ID", "550e8400-e29b-41d4-a716-446655440002")
	w := httptest.NewRecorder()
	s.handleRoleTemplateApply(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("comma-list admin scope must pass the gate -> 501, got %d", w.Code)
	}
}

// (#609 R37) policy canon: error arms use nested writeJSONError.
func TestRoleTemplateApply_NestedEnvelope(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	w := httptest.NewRecorder()
	s.handleRoleTemplateApply(w, httptest.NewRequest(http.MethodPost, "/api/v1/policies/role-templates/apply", bytes.NewReader([]byte(`{}`))))
	if !strings.Contains(w.Body.String(), `"message"`) {
		t.Fatalf("403 must use nested error envelope, got: %s", w.Body.String())
	}
}
