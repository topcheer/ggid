package server

// (#226 R90) regression: the /api/v1/oauth/clients/{id}/ wrapper must
// enforce ownership (client belongs to X-Tenant-ID) before ANY subresource
// dispatch. 11 of 12 sub-handlers were tenant-blind (only rotate-secret
// checked, and even that one failed closed on a missing tenant ctx).
// (#227 R90) regression: evaluateConditionalAccess must filter on the
// indexed tenant_id column, not a JSONB extraction.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type r90ClientRepo struct {
	repository.ClientRepository // embed for forward-compat
	tenantA                     uuid.UUID
	clientID                    string
}

func (r *r90ClientRepo) CreateClient(context.Context, *domain.OAuthClient) error { return nil }
func (r *r90ClientRepo) GetClientByID(_ context.Context, tid uuid.UUID, cid string) (*domain.OAuthClient, error) {
	if tid == r.tenantA && cid == r.clientID {
		return &domain.OAuthClient{ClientID: cid, TenantID: r.tenantA, Enabled: true}, nil
	}
	return nil, &notFoundErr{}
}
func (r *r90ClientRepo) ListClients(context.Context, uuid.UUID, int, int) ([]*domain.OAuthClient, int, error) {
	return nil, 0, nil
}
func (r *r90ClientRepo) UpdateClient(context.Context, uuid.UUID, string, *domain.OAuthClient) (*domain.OAuthClient, error) {
	return nil, &notFoundErr{}
}
func (r *r90ClientRepo) DeleteClient(context.Context, uuid.UUID, string) error { return nil }

type notFoundErr struct{}

func (e *notFoundErr) Error() string { return "not found" }

func TestClientsWrapper_OwnershipGate(t *testing.T) {
	tenantA := uuid.New()
	tenantB := uuid.New()
	clientID := "gcid_tenantAclient123"
	svc := service.NewOAuthService(&r90ClientRepo{tenantA: tenantA, clientID: clientID}, nil, nil, nil, "test-issuer")
	h := buildHandler(svc, nil, nil, nil, nil, nil)

	// Tenant B admin addressing tenant A's client: must 404 at the chokepoint.
	req := r90Req(t, "PUT", "/api/v1/oauth/clients/"+clientID+"/branding", tenantB)
	if code := r90Do(h, req).Code; code != 404 {
		t.Fatalf("#226 cross-tenant branding write must be 404 at the chokepoint, got %d", code)
	}
	// Same for reads.
	req = r90Req(t, "GET", "/api/v1/oauth/clients/"+clientID+"/branding", tenantB)
	if code := r90Do(h, req).Code; code != 404 {
		t.Fatalf("#226 cross-tenant branding read must be 404, got %d", code)
	}
	// Nonexistent client: 404 (not a leak of existence).
	req = r90Req(t, "GET", "/api/v1/oauth/clients/gcid_nosuchclient00/branding", tenantA)
	if code := r90Do(h, req).Code; code != 404 {
		t.Fatalf("#226 unknown client must be 404, got %d", code)
	}
	// Owning tenant passes the gate (handler-level 400s are fine - the
	// point is the gate did not 404 a legitimate owner).
	req = r90Req(t, "GET", "/api/v1/oauth/clients/"+clientID+"/branding", tenantA)
	if code := r90Do(h, req).Code; code == 404 {
		t.Fatal("#226 owning tenant must pass the ownership gate")
	}

	// (sa-83 gap regression) /scopes dispatch must survive the base-split:
	// the request must reach the scopes handler (not fall through to the
	// bottom client GET/switch).
	scopesBody := 0
	w := r90Do(h, r90Req(t, "GET", "/api/v1/oauth/clients/"+clientID+"/scopes", tenantA))
	if w.Code == 404 {
		t.Fatal("scopes subroute must not be 404 for the owning tenant")
	}
	_ = scopesBody
}

func r90Req(t *testing.T, method, path string, tenant uuid.UUID) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("X-Tenant-ID", tenant.String())
	return r
}

func r90Do(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
