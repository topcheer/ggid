package httpserver

// (#66 R32) Regression: retention policy ownership checks must fail CLOSED
// when the policy store errors - previously the GetJSON error was swallowed,
// skipping the tenant comparison entirely (cross-tenant hijack via PUT) and
// returning phantom success on failed writes.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func retentionDeadRepo(t *testing.T) *HTTPServer {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Skipf("cannot construct lazy pool: %v", err)
	}
	t.Cleanup(p.Close)
	s := NewHTTPServer(nil)
	s.SetMemMapRepo2(&auditMemoryMapRepo2{pool: p})
	return s
}

func retentionReq(t *testing.T, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	s := retentionDeadRepo(t)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	req.Header.Set("X-Scopes", "platform:admin") // (#665 R56) mutations now gated
	w := httptest.NewRecorder()
	s.handleRetentionPolicies(w, req)
	return w
}

func TestRetentionPolicy_PutStoreErrorFailsClosed(t *testing.T) {
	w := retentionReq(t, http.MethodPut, "/api/v1/audit/retention-policies?id="+uuid.New().String(),
		`{"event_type":"user.login","retention_days":30,"action":"delete"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT with failing store must fail closed 500, got %d: %s", w.Code, w.Body.String())
	}
}

func TestRetentionPolicy_DeleteStoreErrorFailsClosed(t *testing.T) {
	w := retentionReq(t, http.MethodDelete, "/api/v1/audit/retention-policies?id="+uuid.New().String(), "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("DELETE with failing store must fail closed 500, got %d: %s", w.Code, w.Body.String())
	}
}

func TestRetentionPolicy_PostStoreErrorIsNotPhantomCreated(t *testing.T) {
	w := retentionReq(t, http.MethodPost, "/api/v1/audit/retention-policies",
		`{"event_type":"user.login","retention_days":30,"action":"delete"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("POST with failing store must 500, not phantom 201, got %d: %s", w.Code, w.Body.String())
	}
}

// (#665 R56) retention mutations now gated like every config face.
func TestRetention_PutGated(t *testing.T) {
	s := retentionDeadRepo(t)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/audit/retention", strings.NewReader(`{"retention_days":30}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", uuid.New().String())
	w := httptest.NewRecorder()
	s.handleRetention(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated retention PUT must 403, got %d", w.Code)
	}
}
