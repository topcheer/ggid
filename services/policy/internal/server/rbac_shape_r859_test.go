package httpserver

// (#859 R61) companion pin: the roles permissions GET must answer the
// single map shape (nil-pool degraded leg included) - the old code
// returned a bare array on one leg and a map on the other. The 500-on-
// query-error legs need a live pool (docker replay territory); what unit
// tests can pin is the response-shape parity fixed here.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRoleRoutePermissions_NilPool_MapShape_R859(t *testing.T) {
	s := &HTTPServer{} // nil pool
	req := httptest.NewRequest(http.MethodGet, "/api/v1/roles/00000000-0000-0000-0000-000000000000/permissions?type=route", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	s.handleRoleRoutePermissions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("nil-pool GET should stay 200 (degraded), got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response must be the map shape, got bare array / bad json: %v (%s)", err, w.Body.String())
	}
	if _, ok := resp["permissions"]; !ok {
		t.Fatal("map shape must carry permissions key")
	}
	if _, ok := resp["total"]; !ok {
		t.Fatal("map shape must carry total key")
	}
}
