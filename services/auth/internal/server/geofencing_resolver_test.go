package server

// (#136 R56) regression: tenantFromRequest was the only header-first
// resolver in the codebase - a client X-Tenant-Id overrode the verified
// context tenant. Now claims/context-first, mismatch rejected.

import (
	"context"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTenantFromRequest_MismatchRejected(t *testing.T) {
	ctx := context.WithValue(context.Background(), "tenant_id", "11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/geofencing", nil)
	req = req.WithContext(ctx)
	req.Header.Set("X-Tenant-Id", "22222222-2222-2222-2222-222222222222")
	if got := tenantFromRequest(req); got != "" {
		t.Errorf("header/context mismatch must yield empty (400 upstream), got %q", got)
	}
}

func TestTenantFromRequest_ContextPreferredOverHeader(t *testing.T) {
	ctx := context.WithValue(context.Background(), "tenant_id", "11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/geofencing", nil)
	req = req.WithContext(ctx)
	req.Header.Set("X-Tenant-Id", "11111111-1111-1111-1111-111111111111")
	if got := tenantFromRequest(req); got != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("matching header+context should resolve, got %q", got)
	}
}

func TestTenantFromRequest_HeaderFallback_ValidUUIDOnly(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/geofencing", nil)
	req.Header.Set("X-Tenant-Id", "not-a-uuid")
	if got := tenantFromRequest(req); got != "" {
		t.Errorf("non-UUID header must yield empty, got %q", got)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/geofencing", nil)
	req2.Header.Set("X-Tenant-Id", "33333333-3333-3333-3333-333333333333")
	if got := tenantFromRequest(req2); got != "33333333-3333-3333-3333-333333333333" {
		t.Errorf("valid UUID header fallback should resolve, got %q", got)
	}
}

// (#140 R57) rule-create validation regression: unvalidated rules used to
// persist verbatim (case-sensitive 'us' never matched 'US') and DB
// failures were swallowed.
func TestGeofenceCreateValidation(t *testing.T) {
	h := &Handler{} // pool==nil: persistence branch skipped
	// priority out of range
	body := `{"name":"r","action":"deny","priority":5000,"allowed_countries":["US"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/geofencing", strings.NewReader(body))
	req.Header.Set("X-Tenant-Id", "11111111-1111-1111-1111-111111111111")
	rec := httptest.NewRecorder()
	h.handleGeofencing(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("priority 5000: expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	// bad country code
	body = `{"name":"r","action":"deny","priority":1,"allowed_countries":["usa"]}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/geofencing", strings.NewReader(body))
	req.Header.Set("X-Tenant-Id", "11111111-1111-1111-1111-111111111111")
	rec = httptest.NewRecorder()
	h.handleGeofencing(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("country 'usa': expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	// lowercase valid code is accepted (normalized), pool==nil -> created
	body = `{"name":"r","action":"deny","priority":1,"allowed_countries":["us"]}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/geofencing", strings.NewReader(body))
	req.Header.Set("X-Tenant-Id", "11111111-1111-1111-1111-111111111111")
	rec = httptest.NewRecorder()
	h.handleGeofencing(rec, req)
	if rec.Code != http.StatusCreated {
		t.Errorf("normalized 'us': expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"US"`) {
		t.Errorf("country should be normalized to uppercase, got %s", rec.Body.String())
	}
	// cleanup in-memory rule from the created case
	geofenceStore.Lock()
	for id, r := range geofenceStore.rules {
		if r.TenantID == "11111111-1111-1111-1111-111111111111" {
			delete(geofenceStore.rules, id)
		}
	}
	geofenceStore.Unlock()
}

// (#669 R58) Conditions list fields capped at 100 entries / 256 chars.
func TestCAPolicy_ConditionsCap(t *testing.T) {
	h := &Handler{}
	_ = h
	if msg := validateConditions(repository.Conditions{GeoCountries: make([]string, 101)}); msg == "" {
		t.Fatal("101 geo entries must be rejected")
	}
	if msg := validateConditions(repository.Conditions{IPNotInAllowlist: []string{strings.Repeat("1", 257)}}); msg == "" {
		t.Fatal("257-char entry must be rejected")
	}
	if msg := validateConditions(repository.Conditions{GeoCountries: make([]string, 100)}); msg != "" {
		t.Fatalf("100 entries must pass, got %q", msg)
	}
}

// (#sa-49 R44) rule name is capped at creation - it was the only
// unvalidated field (priority/lists all capped) and flowed into the
// unbounded TEXT column plus every check response's matched_rule echo.
func TestGeofencingCreate_NameTooLongRejected(t *testing.T) {
	h := &Handler{}
	body := `{"name":"` + strings.Repeat("x", 201) + `","priority":1,"action":"allow"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/geofencing", strings.NewReader(body))
	req.Header.Set("X-Tenant-Id", "11111111-1111-1111-1111-111111111111")
	rec := httptest.NewRecorder()
	h.handleGeofencing(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("201-char name must be 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "name too long") {
		t.Fatalf("expected name-too-long error, got: %s", rec.Body.String())
	}
}
