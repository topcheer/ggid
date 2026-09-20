package server

// (#956 R58) list-semantics handlers folded DB errors into fake-empty 200s
// (rows, _ = repo.X; nil -> empty array -> 200). #949 canon: honest 500.
// Pinned with a bad pool (127.0.0.1:1 -> connection refused): every list
// read must surface 500, not an empty-200 lie.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func badPool_r956(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Skipf("cannot construct bad pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func tenantReq_r956(method, target string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	tc := &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}
	return req.WithContext(ggidtenant.WithContext(req.Context(), tc))
}

func TestListDBErrorsNotFoldedToEmpty200_r956(t *testing.T) {
	pool := badPool_r956(t)
	tenantID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	_ = tenantID

	t.Run("rls status -> 500 (was 200 empty tables)", func(t *testing.T) {
		h := &HTTPHandler{rlsRepo: newRLSRepo(pool)}
		req := httptest.NewRequest(http.MethodGet, "/internal/rls/status", nil)
		req.Header.Set("X-Scopes", "platform:admin")
		w := httptest.NewRecorder()
		h.handleRLSStatus(w, req)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
		}
	})
	t.Run("rate-limit list -> 500 (was 200 empty limits)", func(t *testing.T) {
		h := &HTTPHandler{rateLimitRepo: newRateLimitRepo(pool, nil)}
		w := httptest.NewRecorder()
		h.handleRateLimits(w, tenantReq_r956(http.MethodGet, "/api/v1/tenants/rate-limits"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
		}
	})
	t.Run("secret-broker targets list -> 500 (was 200 empty targets)", func(t *testing.T) {
		h := &HTTPHandler{secretBrokerRepo: newSecretBrokerRepo(pool)}
		w := httptest.NewRecorder()
		tc := &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}
		h.sbTargets(w, httptest.NewRequest(http.MethodGet, "/api/v1/secret-broker/targets", nil), tc)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
		}
	})
	t.Run("federation entities list -> 500 (was 200 empty entities)", func(t *testing.T) {
		h := &HTTPHandler{fedRepo: newFederationRepo(pool)}
		w := httptest.NewRecorder()
		h.fedEntities(w, tenantReq_r956(http.MethodGet, "/api/v1/federation/entities"))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
		}
	})
}

// nil-repo degradation stays honest (no 500 when no DB is configured):
// handlers keep the pre-existing nil-repo skip behavior.
func TestListNilRepoDegradationPreserved_r956(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodGet, "/internal/rls/status", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleRLSStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("nil-repo degradation must stay 200, got %d (body: %s)", w.Code, w.Body.String())
	}
}
