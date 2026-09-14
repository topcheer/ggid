package server

// (#664 R56) malformed window params must 400, not silently widen.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestImpersonationAudit_MalformedWindow400(t *testing.T) {
	tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/impersonation-audit?from=2026-7-01T00:00:00Z", nil)
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	(&HTTPHandler{}).handleImpersonationAudit(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed from must 400, got %d: %s", w.Code, w.Body.String())
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/identity/impersonation-audit?to=not-a-time", nil)
	req2 = req2.WithContext(ggidtenant.WithContext(req2.Context(), &ggidtenant.Context{TenantID: tid}))
	req2.Header.Set("X-Scopes", "platform:admin")
	w2 := httptest.NewRecorder()
	(&HTTPHandler{}).handleImpersonationAudit(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("malformed to must 400, got %d", w2.Code)
	}
}
