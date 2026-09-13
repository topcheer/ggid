package httpserver

// (#595 R32) anomaly-rule bounds: negative threshold fired every eval
// (flooding), huge threshold / negative window never fired (dead detector).
// (#596 C2) correlate garbage time_range now 400s instead of silent 1h.

import (
	"net/http"
	"testing"
)

func TestAnomalyRules_Bounds(t *testing.T) {
	srv := newTestServer(nil, nil)
	cases := []struct{ name, body string }{
		{"negative threshold", `{"name":"r","action":"user.login.failed","threshold":-1,"window_minutes":5}`},
		{"huge threshold", `{"name":"r","action":"user.login.failed","threshold":2000000000,"window_minutes":5}`},
		{"negative window", `{"name":"r","action":"user.login.failed","threshold":5,"window_minutes":-1}`},
		{"garbage severity", `{"name":"r","action":"user.login.failed","threshold":5,"window_minutes":5,"severity":"loud"}`},
	}
	for _, c := range cases {
		w := doRequest(srv, "POST", "/api/v1/audit/rules?tenant_id="+testTenantID.String(), c.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s must 400, got %d", c.name, w.Code)
		}
	}
	// valid high severity stays accepted (live contract)
	w := doRequest(srv, "POST", "/api/v1/audit/rules?tenant_id="+testTenantID.String(), `{"name":"r2","action":"user.login.failed","threshold":5,"window_minutes":5,"severity":"high"}`)
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("valid rule must pass, got %d", w.Code)
	}
}

func TestSearch_LogicParamContract(t *testing.T) {
	srv := newTestServer(nil, nil)
	// (#596 C2 R32) logic used to accept ONLY lowercase "or" - "OR" silently
	// AND-ed. Now case-insensitive, garbage is an honest 400.
	if w := doRequest(srv, "GET", "/api/v1/audit/search?q=login+register&logic=OR&tenant_id="+testTenantID.String(), ""); w.Code != http.StatusOK {
		t.Fatalf("uppercase OR must be accepted, got %d", w.Code)
	}
	if w := doRequest(srv, "GET", "/api/v1/audit/search?q=login+register&logic=xor&tenant_id="+testTenantID.String(), ""); w.Code != http.StatusBadRequest {
		t.Fatalf("garbage logic must 400, got %d", w.Code)
	}
}
