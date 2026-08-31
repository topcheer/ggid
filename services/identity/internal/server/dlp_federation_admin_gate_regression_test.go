package server

// (#113 R48) Regression: DLP policy and federation entity/transform-rule
// mutation requires an admin scope AND verified tenant context (nil tc no
// longer falls through trusting the body tenant).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDLPAndFederation_AdminGate(t *testing.T) {
	h := &HTTPHandler{}

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"dlp-post", http.MethodPost, "/api/v1/identity/dlp/policies", `{"name":"p","trigger":"t"}`},
		{"dlp-put", http.MethodPut, "/api/v1/identity/dlp/policies/11111111-1111-1111-1111-111111111111", `{"name":"p"}`},
		{"dlp-delete", http.MethodDelete, "/api/v1/identity/dlp/policies/11111111-1111-1111-1111-111111111111", ""},
		{"fed-entity-post", http.MethodPost, "/api/v1/identity/federation/entities", `{"entity_id":"e","entity_name":"n"}`},
		{"fed-transform-post", http.MethodPost, "/api/v1/identity/federation/transform-rules", `{"name":"t"}`},
	}
	for _, tc := range cases {
		// No admin scope -> 403.
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rr := httptest.NewRecorder()
		if tc.path[:3] == "/ap" && strings.Contains(tc.path, "dlp") {
			h.handleDLP(rr, req)
		} else {
			h.handleFederation(rr, req)
		}
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s without admin scope: got %d want 403 (#113)", tc.name, rr.Code)
		}
	}

	// Admin scope but nil tenant context -> still 403 (body tenant no longer trusted).
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Scopes", "tenant:admin")
		rr := httptest.NewRecorder()
		if strings.Contains(tc.path, "dlp") {
			h.handleDLP(rr, req)
		} else {
			h.handleFederation(rr, req)
		}
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s admin-but-no-tenant: got %d want 403 (#113)", tc.name, rr.Code)
		}
	}

	// GET stays reachable (tenant-scoped read, no admin requirement).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/federation/entities", nil)
	rr := httptest.NewRecorder()
	h.handleFederation(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Errorf("fed entities GET must not require admin scope (#113)")
	}
}
