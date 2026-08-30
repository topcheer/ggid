package server

// (#60 R30) Regression: API key minting/listing must enforce caller
// entitlements - previously any tenant user could mint any whitelisted
// scope and enumerate the whole tenant's keys.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func apiKeyDeadPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Skipf("cannot construct lazy pool: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func apiKeyReq(t *testing.T, method, body, scopes string) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handler{pool: apiKeyDeadPool(t)}
	req := httptest.NewRequest(method, "/api/v1/auth/api-keys", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	return w
}

func TestAPIKeys_ListWithoutManagementScopeForbidden(t *testing.T) {
	for _, scopes := range []string{"", "users:read", "audit:read"} {
		w := apiKeyReq(t, http.MethodGet, "", scopes)
		if w.Code != http.StatusForbidden {
			t.Fatalf("scopes=%q: expected 403 for tenant-wide list, got %d", scopes, w.Code)
		}
	}
}

func TestAPIKeys_ListWithAdminScopePassesGate(t *testing.T) {
	w := apiKeyReq(t, http.MethodGet, "", "tenant:admin")
	// Gate passes; dead pool fails the actual list (500).
	if w.Code == http.StatusForbidden {
		t.Fatalf("tenant:admin must pass the list gate, got 403: %s", w.Body.String())
	}
}

func TestAPIKeys_CreateScopeNotEntitledForbidden(t *testing.T) {
	w := apiKeyReq(t, http.MethodPost, `{"name":"esc","scopes":["users:write"]}`, "users:read")
	if w.Code != http.StatusForbidden {
		t.Fatalf("viewer minting users:write must be 403, got %d: %s", w.Code, w.Body.String())
	}
}

func TestAPIKeys_CreateNoScopeContextForbidden(t *testing.T) {
	// Fail-closed: no gateway scope context at all.
	w := apiKeyReq(t, http.MethodPost, `{"name":"esc","scopes":["users:write"]}`, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing scope context must be 403, got %d", w.Code)
	}
}

func TestAPIKeys_CreateEntitledScopePassesGate(t *testing.T) {
	w := apiKeyReq(t, http.MethodPost, `{"name":"ok","scopes":["users:write"]}`, "users:write")
	// Gate passes; dead pool fails the insert (500) - proving entitlement OK.
	if w.Code == http.StatusForbidden {
		t.Fatalf("entitled scope must pass the gate, got 403: %s", w.Body.String())
	}
}

func TestAPIKeys_AdminMayMintAnyWhitelistedScope(t *testing.T) {
	w := apiKeyReq(t, http.MethodPost, `{"name":"ok","scopes":["users:write"]}`, "tenant:admin")
	if w.Code == http.StatusForbidden {
		t.Fatalf("tenant:admin must bypass entitlement check, got 403: %s", w.Body.String())
	}
}

// guard against unused-import churn during edits
var _ = time.Second
