package server

// (#218 R87) regression: POST /api/v1/agents/register must be admin-scope
// gated with tenant/owner derived ONLY from gateway-verified headers (body
// values ignored) and allowed_scopes bounded to the caller's own scopes.
// The old handler took the ENTIRE AgentRegistration from the body with no
// auth check - cross-tenant registry writes with forged ownership.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestAgentRegister_AdminScopeAndHeaderIdentity(t *testing.T) {
	h := buildHandler(nil, nil, nil, nil, nil, nil) // nil deps safe: gate fires first
	tenant := uuid.New().String()
	owner := uuid.New().String()

	do := func(scopes, tid, uid string) *httptest.ResponseRecorder {
		body := `{"name":"agent","tenant_id":"` + uuid.New().String() + `","owner_user_id":"` + uuid.New().String() + `","allowed_scopes":["*","users:read"]}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/register", bytes.NewReader([]byte(body)))
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		if tid != "" {
			req.Header.Set("X-Tenant-ID", tid)
		}
		if uid != "" {
			req.Header.Set("X-User-ID", uid)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// No admin scope -> 403 (previously: body-only registration succeeded).
	if w := do("", tenant, owner); w.Code != http.StatusForbidden {
		t.Errorf("#218 no-scope: got %d, want 403", w.Code)
	}
	// Viewer-style scopes -> 403.
	if w := do("openid profile users:read", tenant, owner); w.Code != http.StatusForbidden {
		t.Errorf("#218 non-admin scopes: got %d, want 403", w.Code)
	}
	// Admin scope but missing tenant header -> 400 (body tenant_id must NOT be honored).
	if w := do("tenant:admin", "", owner); w.Code != http.StatusBadRequest {
		t.Errorf("#218 missing X-Tenant-ID: got %d, want 400 (body tenant ignored)", w.Code)
	}
	// Admin scope but missing user header -> 400 (body owner_user_id must NOT be honored).
	if w := do("tenant:admin", tenant, ""); w.Code != http.StatusBadRequest {
		t.Errorf("#218 missing X-User-ID: got %d, want 400 (body owner ignored)", w.Code)
	}
}
