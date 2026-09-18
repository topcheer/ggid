package server

// (#888 R29) pins: identityStripClientHeaders must consume the SAME
// whitelist-matching rule as the relay gate (middleware.WhitelistMatch:
// entries without trailing slash = exact match only). The old bare
// strings.HasPrefix over-stripped: a future relay-gated sibling route
// like /api/v1/tenants/resolve-stats would lose its gateway-injected
// identity headers and fail closed.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStripHeadersWhitelistExactMatch_R888(t *testing.T) {
	saw := map[string]string{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw[r.URL.Path] = r.Header.Get("X-Scopes")
		w.WriteHeader(http.StatusOK)
	})
	h := identityStripClientHeaders(next)

	cases := []struct {
		path     string
		stripped bool
	}{
		// Whitelisted paths: headers stripped (exact entries).
		{"/healthz", true},
		{"/api/v1/tenants/resolve", true},
		// NOT whitelisted (prefix siblings): headers must survive so the
		// relay gate + downstream scope checks work.
		{"/api/v1/tenants/resolve-stats", false},
		{"/api/v1/tenants", false},
		{"/api/v1/users", false},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "http://identity"+c.path, nil)
		req.Header.Set("X-Scopes", "identity:read")
		req.Header.Set("X-User-ID", "u-1")
		h.ServeHTTP(httptest.NewRecorder(), req)
		got, ok := saw[c.path]
		if !ok {
			t.Fatalf("%s: handler not reached", c.path)
		}
		if c.stripped && got != "" {
			t.Errorf("%s: X-Scopes must be stripped on whitelisted path, got %q", c.path, got)
		}
		if !c.stripped && got == "" {
			t.Errorf("%s: X-Scopes must survive on non-whitelisted path (was over-stripped by prefix match)", c.path)
		}
	}
}
