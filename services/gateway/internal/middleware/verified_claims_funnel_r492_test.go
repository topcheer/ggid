package middleware

// (#744 R492) The REAL funnel pin: buildVerifiedClaims feeds the context
// claimsKey consumed by every X-Scopes serialization point (the two proxy
// directors in router.go, the ZTNA router). The R491 boundary fix landed in
// JWTClaimExtraction, which turned out to be never mounted - this pins the
// fix at the source: comma-carrying scope elements must not survive into
// the verified claims struct at all.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestBuildVerifiedClaims_DropsCommaScopes_R492(t *testing.T) {
	c := buildVerifiedClaims(jwt.MapClaims{
		"sub":   "u1",
		"scope": "users:read x,platform:admin x,tenant:admin",
	})
	for _, sc := range c.Scopes {
		if strings.Contains(sc, ",") {
			t.Errorf("comma scope element %q survived buildVerifiedClaims: %v", sc, c.Scopes)
		}
	}
	if len(c.Scopes) != 1 || c.Scopes[0] != "users:read" {
		t.Errorf("legitimate element lost: %v", c.Scopes)
	}

	// End-to-end through the real director path: claims stored in context
	// by JWTAuth, read back by ExtractJWTClaims, then comma-joined the way
	// router.go does - no admin member may survive the Split simulation.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	req = req.WithContext(WithVerifiedClaims(req.Context(), c))
	got := strings.Join(ExtractJWTClaims(req).Scopes, ",")
	for _, member := range strings.Split(got, ",") {
		m := strings.TrimSpace(member)
		if m == "platform:admin" || m == "tenant:admin" {
			t.Errorf("joined X-Scopes %q re-splits into injected admin member %q", got, m)
		}
	}
}
