package httpserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// doRequestTenant sends a request with a SPECIFIC X-Tenant-ID header - for
// cross-tenant isolation tests.
func doRequestTenant(srv *HTTPServer, method, path, body, tenantID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", tenantID)
	w := httptest.NewRecorder()
	srv.handleEvidenceVersioning(w, req)
	return w
}

// (#165 R66) evidence versioning requires a validated tenant - the #152 R61
// fix covered the attachment sibling only.
func TestEvidenceVersioning_MissingTenantRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/abc/version", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	srv.handleEvidenceVersioning(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without tenant header, got %d", w.Code)
	}
}

// (#165 R66) versions written under tenant A are invisible to tenant B.
func TestEvidenceVersioning_CrossTenantIsolation(t *testing.T) {
	srv := newTestServer(nil, nil)
	tenantA := uuid.New().String()
	tenantB := uuid.New().String()
	evidenceID := uuid.New().String()

	// Tenant A creates a version.
	w := doRequestTenant(srv, http.MethodPost, "/api/v1/audit/compliance/evidence/"+evidenceID+"/version",
		`{"content":{"k":"v"},"created_by":"a-admin"}`, tenantA)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 for tenant A create, got %d: %s", w.Code, w.Body.String())
	}

	// Tenant B lists the same evidenceID: must see nothing.
	w = doRequestTenant(srv, http.MethodGet, "/api/v1/audit/compliance/evidence/"+evidenceID+"/versions", "", tenantB)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"total":0`) {
		t.Errorf("tenant B must not see tenant A's versions, got: %s", w.Body.String())
	}

	// Tenant A still sees its version.
	w = doRequestTenant(srv, http.MethodGet, "/api/v1/audit/compliance/evidence/"+evidenceID+"/versions", "", tenantA)
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Errorf("tenant A should see exactly 1 version, got: %s", w.Body.String())
	}
}

// (#165 R66) audit-trail requires a validated tenant (the store has no
// writers today, but the gate must exist before one is added).
func TestEvidenceAuditTrail_MissingTenantRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/evidence/abc/audit-trail", nil)
	w := httptest.NewRecorder()
	srv.handleEvidenceAuditTrail(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without tenant header, got %d", w.Code)
	}
}

// (#165 R66) auto-tag requires a validated tenant and writes tenant-scoped.
func TestEvidenceAutoTag_MissingTenantRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/evidence/abc/auto-tag", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	srv.handleEvidenceAutoTag(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without tenant header, got %d", w.Code)
	}
	_ = fmt.Sprint()
}
