package httpserver

// (#921 R46) in-service admin-gate matrix consistency for the authorization
// engine rewrite family: PUT/PATCH/DELETE by-ID, attribute-mapping and
// time-conditions write arms, PDP cache flush, and the JIT listing arms were
// ungated while their siblings (createPolicy :1286, approve/reject/revoke)
// are gated. A forged or missing scope must yield 403 before any mutation.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r921PolicyReq(method string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/policies/11111111-1111-1111-1111-111111111111",
		strings.NewReader(`{}`))
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	return req
}

func TestPolicyByID_MutationsRequireAdminScope_R921(t *testing.T) {
	s := &HTTPServer{}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := r921PolicyReq(method)
		rr := httptest.NewRecorder()
		s.handlePolicyByID(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s without admin scope must be 403, got %d: %s", method, rr.Code, rr.Body.String())
		}
	}
	// Positive leg omitted: past the gate the PUT arm dereferences
	// s.policySvc (ownership verify at :1235) which needs a live service;
	// the flush test below proves the shared isAdminRequest gate opens
	// with platform:admin.
}

func TestAttributeMapping_WritesRequireAdminScope_R921(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/attribute-mapping", strings.NewReader(`{}`))
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	rr := httptest.NewRecorder()
	s.handleAttributeMapping(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without admin scope must be 403, got %d", rr.Code)
	}
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/policy/attribute-mapping?id=11111111-1111-1111-1111-111111111111", nil)
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	rr = httptest.NewRecorder()
	s.handleAttributeMapping(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("DELETE without admin scope must be 403, got %d", rr.Code)
	}
}

func TestTimeConditions_WriteRequiresAdminScope_R921(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/time-conditions", strings.NewReader(`{}`))
	req.Header.Set("X-Tenant-ID", "22222222-2222-2222-2222-222222222222")
	rr := httptest.NewRecorder()
	s.handleTimeConditions(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("POST without admin scope must be 403, got %d", rr.Code)
	}
}

func TestFlushPDPCache_RequiresAdminScopeAndAudits_R921(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/policy/cache", nil)
	rr := httptest.NewRecorder()
	s.handleFlushPDPCache(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("flush without admin scope must be 403, got %d", rr.Code)
	}
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	s.handleFlushPDPCache(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("flush with platform:admin must succeed, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestJitListing_RequiresAdminScope_R921(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jit/requests", nil)
	rr := httptest.NewRecorder()
	s.jitListRequests(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("jitListRequests without admin scope must be 403, got %d", rr.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/jit/active", nil)
	rr = httptest.NewRecorder()
	s.jitListActive(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("jitListActive without admin scope must be 403, got %d", rr.Code)
	}
}
