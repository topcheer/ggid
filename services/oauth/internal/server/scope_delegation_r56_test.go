package server

// (#664 R56) scope-delegation must 501, never fabricate a chain.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScopeDelegation_501NoFabrication(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/scope-delegation?token=anything-at-all", nil)
	w := httptest.NewRecorder()
	handleScopeDelegation(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("must 501, got %d: %s", w.Code, w.Body.String())
	}
	if b := w.Body.String(); len(b) > 0 && scopeDelegationContains(b, "admin") {
		t.Fatalf("fabricated chain leaked in 501 body: %s", b)
	}
}

func scopeDelegationContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
