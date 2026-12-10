package server

// Registration of a native app's private-use redirect URI (RFC 8252 §7.1):
// admitted for public clients only, through the admin create and update
// endpoints, and still bound to PKCE at the authorize endpoint.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/conf"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type privateSchemeClientRepo struct {
	repository.ClientRepository
	byID map[string]*domain.OAuthClient
}

func (r *privateSchemeClientRepo) CreateClient(_ context.Context, c *domain.OAuthClient) error {
	r.byID[c.ClientID] = c
	return nil
}

func (r *privateSchemeClientRepo) GetClientByID(_ context.Context, _ uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	c := r.byID[clientID]
	if c == nil {
		return nil, errors.New("client not found")
	}
	return c, nil
}

func (r *privateSchemeClientRepo) UpdateClient(_ context.Context, _ uuid.UUID, clientID string, c *domain.OAuthClient) (*domain.OAuthClient, error) {
	r.byID[clientID] = c
	return c, nil
}

const privateSchemeCallback = "gg.ai.debugagents:/oauth/callback"

func newPrivateSchemeHandler(t *testing.T) (http.Handler, *privateSchemeClientRepo) {
	t.Helper()
	repo := &privateSchemeClientRepo{byID: map[string]*domain.OAuthClient{}}
	svc := service.NewOAuthService(repo, nil, nil, nil, "test-issuer")
	return buildHandler(svc, &conf.Config{}, nil, nil, nil, nil), repo
}

func privateSchemeCreate(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("Content-Type", "application/json")
	return r90Do(h, req)
}

func TestClientRegistration_PrivateUseRedirectURI(t *testing.T) {
	h, repo := newPrivateSchemeHandler(t)

	// A public client, such as the iOS and macOS app, registers its callback.
	w := privateSchemeCreate(t, h, `{"name":"friends-app","type":"public","token_endpoint_auth_method":"none","redirect_uris":["`+privateSchemeCallback+`","https://app.example.com/callback"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("public client: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Client *domain.OAuthClient `json:"client"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Client == nil {
		t.Fatalf("create response: %v", err)
	}
	if got := created.Client.RedirectURIs; len(got) != 2 || got[0] != privateSchemeCallback {
		t.Fatalf("registered redirect_uris = %q, want the callback kept exactly as sent", got)
	}
	if !created.Client.IsPublic() || !created.Client.RequiresPKCE() {
		t.Fatalf("the client must be public and held to PKCE")
	}

	// A confidential client may not: it is not held to PKCE, so a code sent
	// to an app's scheme could be used by whoever claims that scheme.
	for _, typ := range []string{"confidential", ""} {
		w := privateSchemeCreate(t, h, `{"name":"web","type":"`+typ+`","redirect_uris":["`+privateSchemeCallback+`"]}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "public clients only") {
			t.Fatalf("type %q: want 400 naming public clients, got %d: %s", typ, w.Code, w.Body.String())
		}
	}
	if len(repo.byID) != 1 {
		t.Fatalf("a refused registration must not store a client; stored %d", len(repo.byID))
	}

	// What was never allowed is still not, for either type.
	for _, uri := range []string{"myapp:/callback", privateSchemeCallback + "#t", "javascript:alert(1)"} {
		for _, typ := range []string{"public", "confidential"} {
			w := privateSchemeCreate(t, h, `{"name":"x","type":"`+typ+`","redirect_uris":["`+uri+`"]}`)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s client registering %q: want 400, got %d: %s", typ, uri, w.Code, w.Body.String())
			}
		}
	}
}

func TestClientRegistration_PrivateUseRedirectURIOnUpdate(t *testing.T) {
	h, repo := newPrivateSchemeHandler(t)
	for _, typ := range []string{"public", "confidential"} {
		w := privateSchemeCreate(t, h, `{"name":"`+typ+`","type":"`+typ+`","redirect_uris":["https://app.example.com/callback"]}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("create %s: want 201, got %d: %s", typ, w.Code, w.Body.String())
		}
	}
	var publicID, confidentialID string
	for id, c := range repo.byID {
		if c.IsPublic() {
			publicID = id
		} else {
			confidentialID = id
		}
	}
	update := func(clientID, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/oauth/clients/"+clientID, strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		req.Header.Set("Content-Type", "application/json")
		return r90Do(h, req)
	}

	w := update(publicID, `{"redirect_uris":["`+privateSchemeCallback+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("public client adding its callback: want 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := repo.byID[publicID].RedirectURIs; len(got) != 1 || got[0] != privateSchemeCallback {
		t.Fatalf("update did not store the callback: %q", got)
	}

	w = update(confidentialID, `{"redirect_uris":["`+privateSchemeCallback+`"]}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "public clients only") {
		t.Fatalf("confidential client adding a private-use URI: want 400 naming public clients, got %d: %s", w.Code, w.Body.String())
	}
	if got := repo.byID[confidentialID].RedirectURIs; len(got) != 1 || got[0] == privateSchemeCallback {
		t.Fatalf("the refused update changed the client: %q", got)
	}

	// A missing client is reported as such, not as a wrong client type.
	w = update("no-such-client", `{"redirect_uris":["`+privateSchemeCallback+`"]}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown client: want 404, got %d: %s", w.Code, w.Body.String())
	}
}

// What the registration is for: the authorize endpoint accepts the app's
// callback as registered, and a public client still cannot start the flow
// without PKCE.
func TestAuthorize_AcceptsRegisteredPrivateUseRedirectURI(t *testing.T) {
	h, _ := newPrivateSchemeHandler(t)
	w := privateSchemeCreate(t, h, `{"name":"friends-app","type":"public","token_endpoint_auth_method":"none","redirect_uris":["`+privateSchemeCallback+`"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: want 201, got %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		Client *domain.OAuthClient `json:"client"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	authorize := func(redirectURI, challenge string) *httptest.ResponseRecorder {
		q := url.Values{}
		q.Set("response_type", "code")
		q.Set("client_id", created.Client.ClientID)
		q.Set("redirect_uri", redirectURI)
		q.Set("state", "s0")
		q.Set("scope", "openid")
		if challenge != "" {
			q.Set("code_challenge", challenge)
			q.Set("code_challenge_method", "S256")
		}
		req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		return r90Do(h, req)
	}

	// Without PKCE the public client is stopped, whatever the redirect URI.
	w = authorize(privateSchemeCallback, "")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "PKCE is required") {
		t.Fatalf("public client without code_challenge: want 400 PKCE is required, got %d: %s", w.Code, w.Body.String())
	}

	// With PKCE the registered callback is accepted: the flow moves on to the
	// hosted login page instead of being refused about the redirect URI.
	w = authorize(privateSchemeCallback, strings.Repeat("a", 43))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "<form") {
		t.Fatalf("registered private-use callback with PKCE: want the login page, got %d: %.200s", w.Code, body)
	}

	// Another spelling of the callback was never registered.
	w = authorize(privateSchemeCallback+"/", strings.Repeat("a", 43))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "redirect_uri not registered") {
		t.Fatalf("unregistered spelling: want 400 redirect_uri not registered, got %d: %s", w.Code, w.Body.String())
	}
}
