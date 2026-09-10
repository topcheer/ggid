package server

// (#471 R265) regression pins for the validation-cap harvest:
// velocity rules (threshold bounds / window duration / action + per_scope
// enums), enrollment campaign status cap, and AAGUID name/description caps.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVelocityRules_PostValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"negative threshold", `{"metric":"login_attempts","window":"60s","threshold":-100,"action":"block"}`},
		{"oversized threshold", `{"metric":"login_attempts","window":"60s","threshold":100001,"action":"block"}`},
		{"junk window", `{"metric":"login_attempts","window":"whenever","threshold":5,"action":"block"}`},
		{"junk action", `{"metric":"login_attempts","window":"60s","threshold":5,"action":"delete-everything"}`},
		{"junk per_scope", `{"metric":"login_attempts","window":"60s","threshold":5,"action":"block","per_scope":"per_universe"}`},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/velocity-rules", strings.NewReader(c.body))
		rec := httptest.NewRecorder()
		(&Handler{}).handleVelocityRules(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", c.name, rec.Code)
		}
	}

	// Seed-shaped rule still accepted.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/velocity-rules",
		strings.NewReader(`{"metric":"login_attempts","window":"60s","threshold":5,"action":"block","per_scope":"per_ip"}`))
	rec := httptest.NewRecorder()
	(&Handler{}).handleVelocityRules(rec, req)
	if rec.Code != http.StatusCreated {
		t.Errorf("valid rule: expected 201, got %d", rec.Code)
	}
}

func TestEnrollmentCampaign_StatusCap(t *testing.T) {
	long := strings.Repeat("s", 33)
	body := `{"name":"c","status":"` + long + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/enrollment/campaigns/", strings.NewReader(body))
	req.Header.Set("X-Scopes", "platform:admin")
	rec := httptest.NewRecorder()
	(&Handler{}).handleEnrollmentCampaigns(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized status: expected 400, got %d", rec.Code)
	}
}

func TestAAGUID_LengthCaps(t *testing.T) {
	longName := strings.Repeat("n", 129)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/aaguids",
		strings.NewReader(`{"aaguid":"11111111-2222-3333-4444-555555555555","name":"`+longName+`"}`))
	rec := httptest.NewRecorder()
	(&Handler{}).addAAGUID(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized name: expected 400, got %d", rec.Code)
	}

	longDesc := strings.Repeat("d", 1025)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/aaguids",
		strings.NewReader(`{"aaguid":"11111111-2222-3333-4444-555555555555","description":"`+longDesc+`"}`))
	rec = httptest.NewRecorder()
	(&Handler{}).addAAGUID(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized description: expected 400, got %d", rec.Code)
	}
}
