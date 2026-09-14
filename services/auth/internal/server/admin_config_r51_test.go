package server

// (#650 R51) numeric-keyed sysconfig PUT must reject negative/unbounded values.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminConfig_NumericBounds(t *testing.T) {
	// direct handler call with a nil-store Handler: bounds run BEFORE the
	// store write, so no store is needed to pin the 400.
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/config/auth.max_attempts",
		strings.NewReader(`{"value":"-5"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleAdminConfig(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("negative numeric value must 400, got %d: %s", w.Code, w.Body.String())
	}
}
