package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/sysconfig"
)

// fakeSysconfigStore is a minimal in-memory sysconfig.Store for handler
// tests (nil-store calls would panic before reaching the assertions).
type fakeSysconfigStore struct{}

func (fakeSysconfigStore) Get(tenantID string) sysconfig.SystemConfig {
	return sysconfig.SystemConfig{}
}
func (fakeSysconfigStore) Set(ctx context.Context, tenantID, key, value string) error {
	return nil
}
func (fakeSysconfigStore) Reset(ctx context.Context, tenantID, key string) error {
	return nil
}
func (fakeSysconfigStore) GetAll(tenantID string) []sysconfig.ConfigKey {
	return nil
}
func (fakeSysconfigStore) Close() error { return nil }

// (#410 R211) admin/config write arms (PUT/reset) are admin-gated; GET
// stays readable. Gate fires before tenant derivation and body decode.
func TestAdminConfigWriteAdminGate(t *testing.T) {
	h := &Handler{sysconfigStore: fakeSysconfigStore{}}

	// Non-admin PUT -> 403.
	req := httptest.NewRequest(http.MethodPut,
		"/api/v1/admin/config/auth.max_attempts",
		strings.NewReader(`{"value":"100"}`))
	req.Header.Set("X-Tenant-ID", "t1")
	rr := httptest.NewRecorder()
	h.handleAdminConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("config PUT without admin scope: got %d want 403 (#410)", rr.Code)
	}

	// Non-admin POST reset -> 403.
	req = httptest.NewRequest(http.MethodPost,
		"/api/v1/admin/config/auth.max_attempts/reset", nil)
	req.Header.Set("X-Tenant-ID", "t1")
	rr = httptest.NewRecorder()
	h.handleAdminConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("config reset without admin scope: got %d want 403 (#410)", rr.Code)
	}

	// Admin PUT passes the gate all the way through (fake store applies).
	req = httptest.NewRequest(http.MethodPut,
		"/api/v1/admin/config/auth.max_attempts",
		strings.NewReader(`{"value":"100"}`))
	req.Header.Set("X-Tenant-ID", "t1")
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleAdminConfig(rr, req)
	if rr.Code == http.StatusForbidden || rr.Code >= 500 {
		t.Fatalf("admin config PUT must pass gate and apply, got %d (#410)", rr.Code)
	}

	// GET stays readable without admin scope (low-sensitivity listing).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/config", nil)
	rr = httptest.NewRecorder()
	h.handleAdminConfig(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("config GET must stay readable, got 403 (#410)")
	}
}
