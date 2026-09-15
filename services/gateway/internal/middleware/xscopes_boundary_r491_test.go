package middleware

// (R491 #744) X-Scopes serialization boundary pin: scope elements carrying
// a comma must never reach the comma-joined X-Scopes header - every
// downstream Split(",") gate would re-split them into extra members
// ("x,platform:admin" -> platform grant downstream).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestXScopes_SerializationDropsCommaElements_R491(t *testing.T) {
	var captured *http.Request
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r
		w.WriteHeader(http.StatusOK)
	})
	h := JWTClaimExtraction(next)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	req = req.WithContext(WithVerifiedClaims(req.Context(), JWTCClaims{
		Subject: "u1",
		Scopes:  []string{"users:read", "x,platform:admin", "x,tenant:admin"},
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("middleware chain: %d", rr.Code)
	}
	got := captured.Header.Get("X-Scopes")
	if got == "" {
		t.Fatal("X-Scopes header not set")
	}
	// Simulate every downstream Split(",") gate: no member may be an admin
	// scope that the gateway itself did not grant element-wise.
	for _, member := range strings.Split(got, ",") {
		m := strings.TrimSpace(member)
		if m == "platform:admin" || m == "tenant:admin" {
			t.Errorf("X-Scopes %q re-splits into injected admin member %q", got, m)
		}
	}
	if !strings.Contains(got, "users:read") {
		t.Errorf("X-Scopes %q lost the legitimate users:read element", got)
	}
}
