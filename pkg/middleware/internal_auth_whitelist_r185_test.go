package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (R185 sa-119/sa-121) whitelist entries used to match by bare
// strings.HasPrefix, so the exact-match entry "/api/v1/tenants/resolve"
// also skipped the relay HMAC gate for "/resolveX" and "/resolve/<sub>".
// The delimiter-bound matcher must reject those while keeping exact
// matches and genuine sub-paths of prefix entries (trailing-slash form).

func TestWhitelistMatch_DelimiterBoundaries(t *testing.T) {
	cases := []struct {
		path, entry string
		want        bool
		desc        string
	}{
		{"/api/v1/tenants/resolve", "/api/v1/tenants/resolve", true, "exact"},
		{"/api/v1/tenants/resolveX", "/api/v1/tenants/resolve", false, "suffix-glued sibling must NOT match"},
		{"/api/v1/tenants/resolve/grant", "/api/v1/tenants/resolve", false, "sub-path of a non-slash entry must NOT match"},
		{"/oauth/token", "/oauth/", true, "prefix entry keeps matching sub-paths"},
		{"/oauthX", "/oauth/", false, "prefix entry does not glue-match"},
		{"/healthz", "/health", false, "health does not swallow healthz"},
		{"/health", "/health", true, "exact health"},
	}
	for _, c := range cases {
		if got := WhitelistMatch(c.path, c.entry); got != c.want {
			t.Errorf("%s: WhitelistMatch(%q, %q) = %v, want %v", c.desc, c.path, c.entry, got, c.want)
		}
	}
}

// The relay middleware itself must NOT pass an over-matched path through
// without HMAC: /api/v1/tenants/resolveX skips the gate only if the old
// prefix bug regresses; with the fix it must be rejected (401).
func TestRelayAuthPathOnly_OverMatchedPrefixRejected(t *testing.T) {
	h := RelayAuthPathOnly(InternalAuthConfig{
		Secret:    []byte("test-secret"),
		Whitelist: []string{"/healthz", "/api/v1/tenants/resolve"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Over-matched sibling: previously took the whitelist pass-through.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tenants/resolveX", nil))
	if w.Code == http.StatusOK {
		t.Fatalf("over-matched sibling /resolveX must NOT take the whitelist pass-through (got %d)", w.Code)
	}

	// Genuine entry still passes.
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/v1/tenants/resolve", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("exact whitelist entry must pass (got %d)", w2.Code)
	}
}
