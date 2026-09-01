package httpserver

// (#181 R72) Regression pins: the bare alias routes must not answer
// non-admin callers, and PUT/DELETE must read back before writing.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sodAliasServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := NewHTTPServer(nil, nil, nil)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// Without platform:admin the alias family must 403 on every method.
func TestSoDAlias_RequiresAdminScope(t *testing.T) {
	ts := sodAliasServer(t)

	// POST
	resp, err := ts.Client().Post(ts.URL+"/api/v1/sod/rules", "application/json",
		strings.NewReader(`{"role_a":"admin","role_b":"auditor"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST without admin scope: expected 403, got %d", resp.StatusCode)
	}

	// PUT
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/sod/rules?id=x", strings.NewReader(`{"role_a":"a","role_b":"b"}`))
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT without admin scope: expected 403, got %d", resp.StatusCode)
	}

	// DELETE
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/sod/rules?id=x", nil)
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("DELETE without admin scope: expected 403, got %d", resp.StatusCode)
	}
}

// With admin scope but a nil store, PUT/DELETE answer the historical
// no-op 200/204 (nothing persisted, no cross-tenant surface); the
// ownership read-back only guards when a store exists.
func TestSoD_AdminPutDelete_NilStoreNoOp(t *testing.T) {
	ts := sodAliasServer(t)

	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/sod/rules?id=x",
		strings.NewReader(`{"role_a":"a","role_b":"b"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("PUT with nil store: expected 200 no-op, got %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/sod/rules?id=x", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE with nil store: expected 204 no-op, got %d", resp.StatusCode)
	}
}

// policy-versions alias: 403 without admin scope, before anything else.
func TestPolicyVersionsAlias_RequiresAdminScope(t *testing.T) {
	ts := sodAliasServer(t)
	req, _ := http.NewRequest(http.MethodGet,
		ts.URL+"/api/v1/policy-versions?policy_id=00000000-0000-0000-0000-000000000001", nil)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("policy-versions GET without admin scope: expected 403, got %d", resp.StatusCode)
	}
}
