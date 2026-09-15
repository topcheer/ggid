package server

// (R482 sa-50 F2/F3) gates + bounds pins for the oauth config write faces:
// POST /api/v1/oauth/resource-allowed and the custom-scope registry. Both
// were previously reachable by ANY authenticated caller (no admin gate, no
// bounds); mirrors the redirect_uri_validation / fapi_config canon.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func adminScopedReq(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("X-Scopes", "platform:admin")
	return req
}

func TestResourceAllowed_GateAndBounds_R482(t *testing.T) {
	// no scope -> 403
	rr := httptest.NewRecorder()
	handleResourceAllowed(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/resource-allowed",
		strings.NewReader(`{"client_id":"c1","resources":["https://r"]}`)))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no-scope POST must 403, got %d: %s", rr.Code, rr.Body.String())
	}

	// tenant-only scope still denied
	rr = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/resource-allowed",
		strings.NewReader(`{"client_id":"c1","resources":["https://r"]}`))
	req.Header.Set("X-Scopes", "tenant:viewer")
	handleResourceAllowed(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant-scope POST must 403, got %d", rr.Code)
	}

	// bounded: >100 entries rejected
	big := `{"client_id":"c1","resources":[` + `"a",` + strings.Repeat(`"a",`, 100) + `"a"]}`
	rr = httptest.NewRecorder()
	handleResourceAllowed(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/resource-allowed", strings.NewReader(big)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf(">100 resources must 400, got %d", rr.Code)
	}

	// entry too long rejected
	long := strings.Repeat("x", 513)
	rr = httptest.NewRecorder()
	handleResourceAllowed(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/resource-allowed",
		strings.NewReader(`{"client_id":"c1","resources":["`+long+`"]}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("513-char resource must 400, got %d", rr.Code)
	}

	// valid with scope -> 200
	rr = httptest.NewRecorder()
	handleResourceAllowed(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/resource-allowed",
		strings.NewReader(`{"client_id":"c1","resources":["https://api.example.com"]}`)))
	if rr.Code != http.StatusOK {
		t.Fatalf("valid POST must 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestScopeCreate_GateAndNameBounds_R482(t *testing.T) {
	// no scope -> 403
	rr := httptest.NewRecorder()
	handleScopes(rr, httptest.NewRequest(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"plain.name"}`)))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no-scope POST must 403, got %d", rr.Code)
	}

	// name with a space (scope-semantic pollution) -> 400
	rr = httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"bad scope"}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("space in name must 400, got %d", rr.Code)
	}

	// name too long -> 400
	rr = httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"`+strings.Repeat("a", 65)+`"}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("65-char name must 400, got %d", rr.Code)
	}

	// description too long -> 400
	rr = httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"ok.name.r482","description":"`+strings.Repeat("d", 513)+`"}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("513-char description must 400, got %d", rr.Code)
	}

	// valid -> 201
	rr = httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"ok.name.r482","description":"fine"}`)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("valid POST must 201, got %d: %s", rr.Code, rr.Body.String())
	}
}

// (R482 sa-52 C2) attributes bounds pin.
func TestScopeCreate_AttributesBounds_R482(t *testing.T) {
	attrs := `"` + strings.Repeat("a", 32) + `"`
	many := `{"name":"attrs.many.r482","attributes":[` + strings.Repeat(attrs+",", 32) + attrs + `]}`
	rr := httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes", strings.NewReader(many)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("33 attributes must 400, got %d", rr.Code)
	}
	long := strings.Repeat("b", 129)
	rr = httptest.NewRecorder()
	handleScopes(rr, adminScopedReq(http.MethodPost, "/api/v1/oauth/scopes",
		strings.NewReader(`{"name":"attrs.long.r482","attributes":["`+long+`"]}`)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("129-char attribute must 400, got %d", rr.Code)
	}
}
