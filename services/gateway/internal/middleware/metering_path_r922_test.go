package middleware

// (#922 R46) metered paths must collapse resource ids to a route template so
// usage GROUP BY path aggregates per endpoint instead of per instance.

import "testing"

func TestNormalizeMeteredPath_R922(t *testing.T) {
	cases := map[string]string{
		"/api/v1/users/550e8400-e29b-41d4-a716-446655440000": "/api/v1/users/{id}",
		"/api/v1/users/550e8400e29b41d4a716446655440000":      "/api/v1/users/{id}",
		"/api/v1/users/42/roles":                              "/api/v1/users/{id}/roles",
		"/api/v1/users/me":                                    "/api/v1/users/me",
		"/api/v1/policies":                                    "/api/v1/policies",
		"/oauth/token":                                        "/oauth/token",
	}
	for in, want := range cases {
		if got := normalizeMeteredPath(in); got != want {
			t.Fatalf("normalizeMeteredPath(%q) = %q, want %q", in, got, want)
		}
	}
}
