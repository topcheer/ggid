package server

// (#330 R143) regression: the /api/v1/oauth/agents/ tree (lifecycle /
// consent / behavior) must be in-service admin-gated (mirroring the
// sibling /api/v1/agents/ tree, #222 R88) and the handlers must fail
// honestly with 501 instead of returning fabricated demo data or growing
// a write-only sync.Map. The old handlers returned hardcoded consent
// requests/alerts for ANY agent id and POSTed verbatim scopes into a
// global map nothing ever read.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestOAuthAgentsTree_AdminGateAndHonest501(t *testing.T) {
	h := buildHandler(nil, nil, nil, nil, nil, nil) // nil deps safe: gate fires first

	tenant := uuid.New().String()
	do := func(method, path, scopes string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Tenant-ID", tenant)
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	validAgent := uuid.New().String()

	// 1. Gate: no admin scope -> 403 for all three subpaths, both methods.
	for _, sub := range []string{"/lifecycle", "/consent", "/behavior"} {
		if w := do(http.MethodGet, "/api/v1/oauth/agents/"+validAgent+sub, ""); w.Code != http.StatusForbidden {
			t.Errorf("no-scope GET %s: got %d, want 403", sub, w.Code)
		}
		if w := do(http.MethodPost, "/api/v1/oauth/agents/"+validAgent+sub, "openid users:read"); w.Code != http.StatusForbidden {
			t.Errorf("non-admin POST %s: got %d, want 403", sub, w.Code)
		}
	}

	// 2. With admin scope: fabricated data is GONE - honest 501s.
	if w := do(http.MethodGet, "/api/v1/oauth/agents/"+validAgent+"/lifecycle", "tenant:admin"); w.Code != http.StatusNotImplemented {
		t.Errorf("lifecycle: got %d, want 501 (no fabricated data)", w.Code)
	}
	if w := do(http.MethodGet, "/api/v1/oauth/agents/"+validAgent+"/consent", "tenant:admin"); w.Code != http.StatusNotImplemented {
		t.Errorf("consent GET: got %d, want 501", w.Code)
	}
	if w := do(http.MethodGet, "/api/v1/oauth/agents/"+validAgent+"/behavior", "tenant:admin"); w.Code != http.StatusNotImplemented {
		t.Errorf("behavior: got %d, want 501", w.Code)
	}

	// 3. Path agentID must be a UUID (previously any junk accepted).
	if w := do(http.MethodGet, "/api/v1/oauth/agents/not-a-uuid/consent", "tenant:admin"); w.Code != http.StatusBadRequest {
		t.Errorf("junk agent id: got %d, want 400", w.Code)
	}
}
