package httpserver

// (#855 R59) companion pins: the policy import family (import /
// from-template / import-yaml) writes real tenant-global policies but had
// no admin gate, and the YAML store had no tenant isolation on GET.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/service"
)

func r855Mux() *http.ServeMux {
	s := NewHTTPServer(nil, service.NewPolicyService(nil), nil)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	return mux
}

func r855Do(mux *http.ServeMux, method, path, body, scopes string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// Import without admin scope must 403 BEFORE any policy is created.
// (The admin-pass path is exercised structurally by the gate ordering: the
// scope check runs before the tenant parse and before CreatePolicy - and
// CreatePolicy on a nil-repo service panics, so it cannot be driven end to
// end here; the yaml test below proves hasAdminScopeAny lets admin through.)
func TestPolicyImport_AdminGate_R855(t *testing.T) {
	mux := r855Mux()
	if rec := r855Do(mux, http.MethodPost, "/api/v1/policies/import",
		`{"policies":[{"name":"pwn","effect":"allow","actions":["*"],"resources":["*"]}]}`, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("import without admin scope: expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// from-template without admin scope must 403.
func TestFromTemplate_AdminGate_R855(t *testing.T) {
	mux := r855Mux()
	if rec := r855Do(mux, http.MethodPost, "/api/v1/policies/from-template/some-template",
		`{}`, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("from-template without admin scope: expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// YAML store: no admin scope -> 403 on both directions; GET is
// tenant-scoped (another tenant's row must not appear in the export).
func TestYAMLPolicy_GateAndTenantIsolation_R855(t *testing.T) {
	mux := r855Mux()
	if rec := r855Do(mux, http.MethodPost, "/api/v1/policies/import-yaml", "name: x\n", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("import-yaml without admin scope: expected 403, got %d", rec.Code)
	}
	if rec := r855Do(mux, http.MethodGet, "/api/v1/policies/export-yaml", "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("export-yaml without admin scope: expected 403, got %d", rec.Code)
	}

	// Seed a row for a DIFFERENT tenant directly in the shadow store, then
	// export as tenant 1 - the foreign row must not leak.
	seed := &YAMLPolicy{Name: "foreign", TenantID: "99999999-9999-9999-9999-999999999999"}
	yamlPolicyMu.Lock()
	yamlPolicies["r855-seed"] = seed
	yamlPolicyMu.Unlock()
	t.Cleanup(func() {
		yamlPolicyMu.Lock()
		delete(yamlPolicies, "r855-seed")
		yamlPolicyMu.Unlock()
	})

	rec := r855Do(mux, http.MethodGet, "/api/v1/policies/export-yaml", "", "tenant:admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("export-yaml with admin scope: expected 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "foreign") {
		t.Fatal("tenant isolation failed: foreign tenant's policy leaked into export")
	}
}
