package server

// (#782 F2/F3/F4 R32) companions: MFA config PUT field validation + GET
// api_key stripping, impersonation upper cap + audit_level enum, registration
// default_role enum + allowed_domains format.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r32Req(method, target, body string) *http.Request {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "platform:admin")
	return req
}

func TestMFAConfig_PutValidation_R32(t *testing.T) {
	h := &Handler{}
	cases := []struct{ name, body string }{
		{"digits 7", `{"totp_settings":{"digits":7}}`},
		{"period 5", `{"totp_settings":{"period":5}}`},
		{"period 999", `{"totp_settings":{"period":999}}`},
		{"webauthn timeout low", `{"webauthn_settings":{"timeout_ms":100}}`},
		{"webauthn origin http", `{"webauthn_settings":{"origin":"http://x"}}`},
		{"backup count 99", `{"backup_codes":{"count":99}}`},
		{"bad factor", `{"allowed_factors":["carrier-pigeon"]}`},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		h.handleMFAConfig(w, r32Req(http.MethodPut, "/mfa/config", tc.body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", tc.name, w.Code)
		}
	}
	// Legitimate minimal config accepted.
	w := httptest.NewRecorder()
	h.handleMFAConfig(w, r32Req(http.MethodPut, "/mfa/config", `{"allowed_factors":["totp","webauthn"],"totp_settings":{"digits":6,"period":30}}`))
	if w.Code != http.StatusOK {
		t.Fatalf("legitimate config rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestMFAConfig_GetStripsAPIKey_R32(t *testing.T) {
	h := &Handler{}
	// PUT a config carrying a push api_key, then GET must not echo it.
	w := httptest.NewRecorder()
	h.handleMFAConfig(w, r32Req(http.MethodPut, "/mfa/config", `{"push_settings":{"provider":"apns","api_key":"sk-secret-material"}}`))
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.handleMFAConfig(w, r32Req(http.MethodGet, "/mfa/config", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("get: %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "sk-secret-material") {
		t.Fatalf("GET echoed PushSettings.APIKey: %s", w.Body.String())
	}
	var cfg MFAConfig
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.PushSettings.APIKey != "" {
		t.Fatalf("api_key not stripped: %q", cfg.PushSettings.APIKey)
	}
}

func TestImpersonationConfig_PutValidation_R32(t *testing.T) {
	h := &Handler{}
	cases := []struct{ name, body string }{
		{"duration huge", `{"max_duration_minutes":1000000000}`},
		{"duration zero", `{"max_duration_minutes":0}`},
		{"bad audit level", `{"max_duration_minutes":60,"audit_level":"yolo"}`},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		h.handleImpersonationConfig(w, r32Req(http.MethodPut, "/impersonation/config", tc.body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", tc.name, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.handleImpersonationConfig(w, r32Req(http.MethodPut, "/impersonation/config", `{"max_duration_minutes":480,"audit_level":"full"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("legitimate 480/full rejected: %d %s", w.Code, w.Body.String())
	}
}

func TestRegistrationConfig_PutValidation_R32(t *testing.T) {
	h := &Handler{}
	cases := []struct{ name, body string }{
		{"bogus default role", `{"default_role":"superadmin9000"}`},
		{"bad domain format", `{"allowed_domains":["not a domain!"]}`},
		{"domain with scheme", `{"allowed_domains":["https://evil.example.com"]}`},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		h.handleRegistrationConfig(w, r32Req(http.MethodPut, "/registration/config", tc.body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", tc.name, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.handleRegistrationConfig(w, r32Req(http.MethodPut, "/registration/config", `{"default_role":"viewer","allowed_domains":["example.com","sub.example.org"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("legitimate config rejected: %d %s", w.Code, w.Body.String())
	}
}
