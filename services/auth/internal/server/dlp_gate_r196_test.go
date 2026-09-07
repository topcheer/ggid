package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#390 R196) DLP policy mutations require admin scope (mirrors the #113
// R48 identity twin); GET listing stays any-auth.
func TestDLPPolicies_MutationsRequireAdminScope(t *testing.T) {
	h := &Handler{}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(m, "/api/v1/auth/dlp/policies", strings.NewReader(`{}`))
		w := httptest.NewRecorder()
		h.handleDLPPoliciesCRUD(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s without admin scope must 403, got %d", m, w.Code)
		}
	}
}
