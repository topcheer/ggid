package middleware

// (#474 R265) regression pin: the AdminOnly 403 must use the canonical
// writeAdminForbidden envelope - X-Request-ID header + request_id body -
// (the previous inline 403 was untraceable; #427/R220 convention).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminOnly_ForbiddenCarriesRequestID(t *testing.T) {
	var inner bool
	mw := AdminOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner = true
	}))
	chain := RequestID(mw) // production order: RequestID outermost

	// No scopes -> fail-closed 403 before the handler runs.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/thing", nil)
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, req)

	if inner {
		t.Fatal("handler must not run without admin scope")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if rid := rec.Header().Get("X-Request-ID"); rid == "" {
		t.Error("403 must carry X-Request-ID header")
	}
	if !strings.Contains(rec.Body.String(), `"request_id":"`) {
		t.Errorf("403 body must embed request_id, got: %s", rec.Body.String())
	}
}
