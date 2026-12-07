package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

// VirtualCourt fix: the admin client API had no way to set auth_methods, the
// field the hosted login page renders its tabs from. Pins the create + update
// wiring and the value validation.

type vcClientRepo struct {
	repository.ClientRepository
	created *domain.OAuthClient
	updated *domain.OAuthClient
}

func (r *vcClientRepo) CreateClient(_ context.Context, c *domain.OAuthClient) error {
	r.created = c
	return nil
}

func (r *vcClientRepo) GetClientByID(_ context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	return &domain.OAuthClient{
		ID: uuid.New(), TenantID: tenantID, ClientID: clientID, Name: "VirtualCourt iOS",
		Type: domain.ClientTypePublic, Enabled: true,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		RedirectURIs:            []string{"https://vc.ggcode.dev/oauth/callback"},
		Scopes:                  []string{"openid", "profile", "email"},
		TokenEndpointAuthMethod: "none",
	}, nil
}

func (r *vcClientRepo) UpdateClient(_ context.Context, _ uuid.UUID, _ string, c *domain.OAuthClient) (*domain.OAuthClient, error) {
	r.updated = c
	return c, nil
}

func vcAdminClientReq(t *testing.T, method, path, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestAdminCreateClient_AuthMethods(t *testing.T) {
	repo := &vcClientRepo{}
	h := buildHandler(service.NewOAuthService(repo, nil, nil, nil, "test-issuer"), nil, nil, nil, nil, nil)

	bad := []struct{ name, body string }{
		{"unknown method", `{"name":"x","client_type":"public","auth_methods":["totp"]}`},
		{"duplicate", `{"name":"x","client_type":"public","auth_methods":["password","password"]}`},
		{"overlong string", `{"name":"x","client_type":"public","auth_methods":["` + strings.Repeat("p", 64) + `"]}`},
		{"too many", `{"name":"x","client_type":"public","auth_methods":["password","passkey","sms_otp","email_otp","password"]}`},
	}
	for _, tc := range bad {
		w := r90Do(h, vcAdminClientReq(t, http.MethodPost, "/api/v1/oauth/clients", tc.body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d body=%s", tc.name, w.Code, w.Body.String())
		}
		if repo.created != nil {
			t.Errorf("%s: rejected request must not reach the repository", tc.name)
		}
	}

	good := `{"name":"VirtualCourt iOS","client_type":"public","grant_types":["authorization_code","refresh_token"],"response_types":["code"],"redirect_uris":["https://vc.ggcode.dev/oauth/callback"],"auth_methods":["password","email_otp"]}`
	w := r90Do(h, vcAdminClientReq(t, http.MethodPost, "/api/v1/oauth/clients", good))
	if w.Code != http.StatusCreated {
		t.Fatalf("want 201, got %d body=%s", w.Code, w.Body.String())
	}
	if repo.created == nil {
		t.Fatal("client was not persisted")
	}
	if got := repo.created.GetAuthMethods(); len(got) != 2 || got[0] != "password" || got[1] != "email_otp" {
		t.Fatalf("created client auth_methods = %v, want [password email_otp]", got)
	}
}

func TestAdminUpdateClient_AuthMethods(t *testing.T) {
	repo := &vcClientRepo{}
	h := buildHandler(service.NewOAuthService(repo, nil, nil, nil, "test-issuer"), nil, nil, nil, nil, nil)

	w := r90Do(h, vcAdminClientReq(t, http.MethodPut, "/api/v1/oauth/clients/gcid_vc", `{"auth_methods":["magic_link"]}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d body=%s", w.Code, w.Body.String())
	}

	w = r90Do(h, vcAdminClientReq(t, http.MethodPut, "/api/v1/oauth/clients/gcid_vc", `{"auth_methods":["password","email_otp"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if repo.updated == nil {
		t.Fatal("update was not persisted")
	}
	if got := repo.updated.GetAuthMethods(); len(got) != 2 || got[0] != "password" || got[1] != "email_otp" {
		t.Fatalf("persisted auth_methods = %v, want [password email_otp]", got)
	}
	if bytes.Count(w.Body.Bytes(), []byte(`"auth_methods":["password","email_otp"]`)) != 1 {
		t.Fatalf("response must echo the new auth_methods: %s", w.Body.String())
	}
}
