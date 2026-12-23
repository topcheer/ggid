package server

// (#MEDIUM-2) anonymous tenant self-registration is opt-in via
// IDENTITY_SELF_REGISTER_ENABLED (default OFF). These tests pin the gate so
// a refactor cannot silently re-open the public tenant-farming primitive.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelfRegisterFlagParsing(t *testing.T) {
	t.Setenv(SelfRegisterEnabledEnv, "")
	if selfRegisterEnabled() {
		t.Fatal("flag unset must default to disabled")
	}
	for _, v := range []string{"1", "true", "TRUE", " yes ", "On"} {
		t.Setenv(SelfRegisterEnabledEnv, v)
		if !selfRegisterEnabled() {
			t.Fatalf("%q must enable self-registration", v)
		}
	}
	for _, v := range []string{"0", "false", "no", "off", "", "maybe", "enabled"} {
		t.Setenv(SelfRegisterEnabledEnv, v)
		if selfRegisterEnabled() {
			t.Fatalf("%q must NOT enable self-registration", v)
		}
	}
}

func postSelfRegister(h *HTTPHandler) *httptest.ResponseRecorder {
	body := strings.NewReader(`{"org_name":"Acme","admin":{"email":"a@b.c","password":"Correct-Horse-9!"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/tenants/self-register", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Disabled: the route must be indistinguishable from a non-existent one -
// same status AND same body as the mux's own 404, no JSON hint that the
// endpoint exists.
func TestSelfRegisterDisabledRouteLooksLikeUnknownRoute(t *testing.T) {
	t.Setenv(SelfRegisterEnabledEnv, "")
	h := NewHTTPHandler(nil)

	rec := postSelfRegister(h)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "register") {
		t.Fatalf("404 body discloses the route: %q", rec.Body.String())
	}

	unk := httptest.NewRecorder()
	h.ServeHTTP(unk, httptest.NewRequest(http.MethodPost, "/api/v1/identity/tenants/does-not-exist", nil))
	if unk.Code != rec.Code || strings.TrimSpace(unk.Body.String()) != strings.TrimSpace(rec.Body.String()) {
		t.Fatalf("disabled route (%d %q) differs from unknown route (%d %q)",
			rec.Code, rec.Body.String(), unk.Code, unk.Body.String())
	}
}

// Gate ordering: with the handler built WITHOUT a pool, the enabled route
// reaches the DB check and answers 503 "database not available"; the
// disabled route must still answer 404 - proving the gate runs before any
// request parsing or data access.
func TestSelfRegisterGateRunsBeforeHandlerWork(t *testing.T) {
	h := NewHTTPHandler(nil)

	t.Setenv(SelfRegisterEnabledEnv, "1")
	on := postSelfRegister(h)
	if on.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled route without pool: expected 503, got %d: %s", on.Code, on.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(on.Body.Bytes(), &body); err != nil {
		t.Fatalf("enabled route must answer JSON: %v", err)
	}

	t.Setenv(SelfRegisterEnabledEnv, "")
	if off := postSelfRegister(h); off.Code != http.StatusNotFound {
		t.Fatalf("disabled route must be 404 regardless of pool state, got %d", off.Code)
	}
}
