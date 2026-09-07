package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#404 R208) impersonation audit reader: raw X-Tenant-ID header + no gate
// replaced by admin gate + FromContext fail-closed (honoring the R10 comment).
func TestImpersonationAuditGates(t *testing.T) {
	h := &HTTPHandler{}

	// No admin scope -> 403 (gate fires first).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/impersonation", nil)
	rr := httptest.NewRecorder()
	h.handleImpersonationAudit(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("impersonation audit without admin scope: got %d want 403 (#404)", rr.Code)
	}

	// Admin scope but no tenant ctx -> 403 (header spoofing no longer helps).
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "spoofed-tenant")
	rr = httptest.NewRecorder()
	h.handleImpersonationAudit(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("impersonation audit admin without ctx: got %d want 403 (#404)", rr.Code)
	}
}
