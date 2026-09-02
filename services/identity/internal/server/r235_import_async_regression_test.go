package server

// (#235 R94) regressions: the import-async status endpoint must fail
// CLOSED when tenant context is missing (previously the ownership check
// was a conditional that skipped entirely) and must require the same
// admin scope as its POST sibling.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func r235StatusRequest(t *testing.T, scopes string, tenantCtx *ggidtenant.Context) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/users/import-async/imp-123", nil)
	req.Header.Set("X-Scopes", scopes)
	if tenantCtx != nil {
		req = req.WithContext(ggidtenant.WithContext(context.Background(), tenantCtx))
	}
	w := httptest.NewRecorder()
	return w, req
}

func TestImportAsyncStatus_MissingTenantContextFailsClosed(t *testing.T) {
	h := &HTTPHandler{}
	w, req := r235StatusRequest(t, "tenant:admin", nil)
	h.handleImportAsyncStatus(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#235 missing tenant context must fail closed (403), got %d", w.Code)
	}
}

func TestImportAsyncStatus_NoAdminScopeRejected(t *testing.T) {
	h := &HTTPHandler{}
	w, req := r235StatusRequest(t, "", nil)
	h.handleImportAsyncStatus(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#235 status endpoint without admin scope must be 403, got %d", w.Code)
	}
}
