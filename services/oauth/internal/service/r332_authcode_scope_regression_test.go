package service

// (#332 R146) regression: the authorization-code path previously only
// intersected requested scopes with the client's registered scopes. A
// client REGISTERED with privileged scopes (the seeded gcid-console
// carried 'admin') let any authenticated resource owner echo them into
// the code -> after normalizeAdminScope the exchanged token carried
// tenant:admin = self-minted admin. CreateAuthorizationCode must strip
// privileged scopes from the request (filterSafeScopes) exactly like the
// password grant; role keys come from the DB at issuance (nil pool here,
// so the strip half is what this test pins).

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

func TestCreateAuthorizationCode_PrivilegedScopesStripped(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()

	// A public client REGISTERED with 'admin' (the gcid-console seed shape).
	client := &domain.OAuthClient{
		ID:           uuid.New(),
		TenantID:     testTenantID,
		ClientID:     "console-like",
		Type:         domain.ClientTypePublic,
		RedirectURIs: []string{"http://ggid-console.localhost/auth/callback" /* localhost test URI, matches seeded client shape */},
		Scopes:       []string{"admin", "openid", "profile"},
		Enabled:      true,
	}
	clientRepo.clients["console-like"] = client

	user := uuid.New()
	verifier := "test-verifier-string-with-enough-entropy-1234567890"
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	plainCode, err := svc.CreateAuthorizationCode(context.Background(), &AuthorizeRequest{
		TenantID:            testTenantID,
		ClientID:            "console-like",
		RedirectURI:         "http://ggid-console.localhost/auth/callback", /* localhost test URI, matches seeded client shape */
		ResponseType:        "code",
		State:               "test-state",
		Scope:               []string{"admin", "openid", "profile"},
		UserID:              user,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	if err != nil {
		t.Fatalf("CreateAuthorizationCode: %v", err)
	}

	// The stored code must NOT carry the privileged scope even though the
	// client's registration lists it. Verify via exchange: the resulting
	// access token's scope must not contain admin/tenant:admin.
	resp, err := svc.ExchangeAuthorizationCode(context.Background(), &TokenExchangeRequest{
		TenantID:     testTenantID,
		GrantType:    "authorization_code",
		Code:         plainCode,
		RedirectURI:  "http://ggid-console.localhost/auth/callback", /* localhost test URI, matches seeded client shape */
		ClientID:     "console-like",
		CodeVerifier: verifier,
	})
	if err != nil {
		t.Fatalf("ExchangeAuthorizationCode: %v", err)
	}
	for _, forbidden := range []string{"admin", "tenant:admin", "platform:admin"} {
		if scopeContainsToken(resp.AccessToken, forbidden) {
			t.Errorf("issued token scope contains privileged %q (self-minted admin regression)", forbidden)
		}
	}
	// The non-privileged requested scopes must still be granted.
	if !scopeContainsToken(resp.AccessToken, "openid") {
		t.Error("openid scope missing from issued token")
	}
}

// scopeContainsToken checks whether the scope claim of a JWT (unverified
// parse - test-only) contains the given space-delimited token.
func scopeContainsToken(jwtStr, want string) bool {
	parts := strings.Split(jwtStr, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return false
	}
	for _, s := range strings.Fields(claims.Scope) {
		if s == want {
			return true
		}
	}
	return false
}
