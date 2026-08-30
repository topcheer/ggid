package httpserver

// (#61 R30) Regression: the tenant_id query param must never let a
// non-platform-admin read another tenant's tamper-check results.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func tamperDeadPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Skipf("cannot construct lazy pool: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func tamperReq(t *testing.T, target, tenantHeader, scopesHeader string) *httptest.ResponseRecorder {
	t.Helper()
	s := &HTTPServer{pool: tamperDeadPool(t)}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if tenantHeader != "" {
		req.Header.Set("X-Tenant-ID", tenantHeader)
	}
	if scopesHeader != "" {
		req.Header.Set("X-Scopes", scopesHeader)
	}
	w := httptest.NewRecorder()
	s.handleTamperCheck(w, req)
	return w
}

func TestTamperCheck_ForeignTenantParamForbidden(t *testing.T) {
	caller := uuid.New()
	foreign := uuid.New()
	w := tamperReq(t, "/api/v1/audit/tamper-check?tenant_id="+foreign.String(), caller.String(), "audit:read")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign tenant_id, got %d: %s", w.Code, w.Body.String())
	}
}

func TestTamperCheck_OwnTenantParamPassesGate(t *testing.T) {
	caller := uuid.New()
	// Gate passes; the dead pool then fails the actual query (500).
	w := tamperReq(t, "/api/v1/audit/tamper-check?tenant_id="+caller.String(), caller.String(), "audit:read")
	if w.Code == http.StatusForbidden {
		t.Fatalf("own tenant must pass the gate, got 403: %s", w.Body.String())
	}
}

func TestTamperCheck_NoTenantNonAdminForbidden(t *testing.T) {
	w := tamperReq(t, "/api/v1/audit/tamper-check", "", "audit:read")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without tenant for non-admin, got %d", w.Code)
	}
}

func TestTamperCheck_PlatformAdminCrossTenantAllowed(t *testing.T) {
	foreign := uuid.New()
	// Platform admin may query any tenant; dead pool then 500s the query.
	w := tamperReq(t, "/api/v1/audit/tamper-check?tenant_id="+foreign.String(), uuid.New().String(), "platform:admin")
	if w.Code == http.StatusForbidden {
		t.Fatalf("platform admin cross-tenant must pass the gate, got 403: %s", w.Body.String())
	}
}

// guard against unused-import churn during edits
var _ = time.Second
