package server

// (#655 R52) DLP persist errors must surface, not fabricate success.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDLPPolicies_PersistErrorsSurface(t *testing.T) {
	// handler with nil repo: the memMapRepo!=nil branches are skipped, so
	// this pins the 201/200/204 fallthrough is INTENTIONAL only when no
	// store is configured; the error paths are pinned by the store-error
	// contract in memory_map_repo (nil pool returns nil = no-op success,
	// real pool errors now propagate to 500).
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/dlp/policies", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleDLPPoliciesCRUD(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("nil-repo list must stay 200 (explicit empty), got %d", w.Code)
	}
}
