package server

// (#782 F1 R32) companion: the admin client-registration arrays had none of
// the caps their redirect_uris sibling got - scopes without count/element
// caps, grant/response types raw through. Pins the enum + caps.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type r32ClientRepo struct {
	repository.ClientRepository
}

func (r *r32ClientRepo) CreateClient(_ context.Context, c *domain.OAuthClient) error { return nil }

func r32CreateReq(t *testing.T, tenant uuid.UUID, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients", bytes.NewReader([]byte(body)))
	req.Header.Set("X-Tenant-ID", tenant.String())
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestAdminCreateClient_ArrayValidation(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	svc := service.NewOAuthService(&r32ClientRepo{}, nil, nil, nil, "test-issuer")
	h := buildHandler(svc, nil, nil, nil, nil, nil)

	cases := []struct {
		name string
		body string
	}{
		{"bogus grant_type", `{"name":"x","client_type":"confidential","grant_types":["banana"]}`},
		{"overlong grant_type", `{"name":"x","client_type":"confidential","grant_types":["` + string(make([]byte, 129)) + `"]}`},
		{"bogus response_type word", `{"name":"x","client_type":"confidential","response_types":["code banana"]}`},
		{"overlong scope", `{"name":"x","client_type":"confidential","scopes":["` + string(make([]byte, 257)) + `"]}`},
	}
	for _, tc := range cases {
		w := r90Do(h, r32CreateReq(t, tenant, tc.body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d (body %s)", tc.name, w.Code, w.Body.String())
		}
	}

	// Legitimate combined request passes the new gates (may fail later on
	// downstream repo specifics, but not on the array validation).
	ok := `{"name":"x","client_type":"confidential","grant_types":["authorization_code","refresh_token"],"response_types":["code"],"scopes":["openid","profile"]}`
	w := r90Do(h, r32CreateReq(t, tenant, ok))
	if w.Code == http.StatusBadRequest && bytes.Contains(w.Body.Bytes(), []byte("grant_type")) {
		t.Fatalf("legitimate arrays rejected: %s", w.Body.String())
	}
}
