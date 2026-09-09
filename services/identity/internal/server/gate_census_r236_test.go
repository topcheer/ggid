package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#448 R236 sa-99) literal-route real-write gates: POST /users collection
// create and webhook mutations enforce admin scope themselves.
func TestCreateUser_RequiresAdminScope(t *testing.T) {
	h := &HTTPHandler{}
	body := strings.NewReader(`{"username":"bob","email":"bob@example.com","password":"Sup3rSecret!x"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", body)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	// no X-Scopes: non-admin must be 403 before any write
	w := httptest.NewRecorder()
	h.createUser(context.Background(), w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w.Code)
	}
}

func TestProvisioningWebhooks_MutationsRequireAdminScope(t *testing.T) {
	h := &HTTPHandler{}
	ctx := ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})

	// POST without admin scope: 403 before decode/persist
	post := httptest.NewRequest(http.MethodPost, "/api/v1/users/provisioning-webhooks",
		strings.NewReader(`{"url":"https://hooks.example.test/cb","events":["user.created"]}`)).WithContext(ctx)
	post.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.handleProvisioningWebhooks(w, post)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST: got %d want 403", w.Code)
	}

	// DELETE without admin scope: 403
	del := httptest.NewRequest(http.MethodDelete, "/api/v1/users/provisioning-webhooks?id=22222222-2222-2222-2222-222222222222", nil).WithContext(ctx)
	w2 := httptest.NewRecorder()
	h.handleProvisioningWebhooks(w2, del)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("non-admin DELETE: got %d want 403", w2.Code)
	}

	// GET stays tenant-readable (no 403 - reaches handler body)
	get := httptest.NewRequest(http.MethodGet, "/api/v1/users/provisioning-webhooks", nil).WithContext(ctx)
	w3 := httptest.NewRecorder()
	h.handleProvisioningWebhooks(w3, get)
	if w3.Code == http.StatusForbidden {
		t.Fatalf("admin-scope GET must not 403: got %d", w3.Code)
	}
}
