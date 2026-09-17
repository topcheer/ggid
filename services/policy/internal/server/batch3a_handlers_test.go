package httpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/service"
)


// (#815 R44) the dynamic-roles / auto-assign / campaigns trio ran with zero
// gates on the bare mux - POST wrote global grant rules and cross-tenant
// campaign rows, GET dumped them all. All three must 403 without an admin
// scope now (same canon as role_template/#630 siblings).
func TestPolicyStores_AdminGate_R815(t *testing.T) {
	s := NewHTTPServer(nil, service.NewPolicyService(nil), nil)
	cases := []struct {
		method, path string
	}{
		{http.MethodPost, "/api/v1/policies/dynamic-roles"},
		{http.MethodGet, "/api/v1/policies/dynamic-roles"},
		{http.MethodPost, "/api/v1/policies/access-reviews/auto-assign"},
		{http.MethodGet, "/api/v1/policy/auto-assignment/campaigns"},
	}
	for _, c := range cases {
		var body io.Reader
		if c.method == http.MethodPost {
			body = strings.NewReader(`{}`)
		}
		req := httptest.NewRequest(c.method, c.path, body)
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		rec := httptest.NewRecorder()
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: expected 403 without admin scope, got %d", c.method, c.path, rec.Code)
		}
	}
}

// (#818 R45) access-request duration_days clamp + certification campaigns
// admin gate / whitelist pins.
func TestBatch3a_Validation_R818(t *testing.T) {
	s := NewHTTPServer(nil, service.NewPolicyService(nil), nil)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	post := func(path, body string, scopes string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	// duration_days out of range -> 400 (admin scope present).
	if c := post("/api/v1/policy/access-request/",
		`{"target_role":"r","justification":"j","duration_days":-5,"approver":"a"}`,
		"tenant:admin"); c != http.StatusBadRequest {
		t.Errorf("negative duration_days: expected 400, got %d", c)
	}
	if c := post("/api/v1/policy/access-request/",
		`{"target_role":"r","justification":"j","duration_days":99999,"approver":"a"}`,
		"tenant:admin"); c != http.StatusBadRequest {
		t.Errorf("huge duration_days: expected 400, got %d", c)
	}
	// campaigns: no admin scope -> 403 even with a valid body.
	if c := post("/api/v1/policy/access-certification/campaigns",
		`{"name":"c"}`, ""); c != http.StatusForbidden {
		t.Errorf("campaigns without admin scope: expected 403, got %d", c)
	}
	// campaigns: extra fields are dropped by the whitelist (name only).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/access-certification/campaigns",
		strings.NewReader(`{"name":"c","evil_key":"<1MB>","nested":{"deep":true}}`))
	req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
	req.Header.Set("X-Scopes", "tenant:admin")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("campaigns valid body: expected 201, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "evil_key") {
		t.Error("whitelist failed: passthrough field reached the response/store")
	}
}
