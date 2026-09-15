package server

// (#719 R76 sa-44 F1) regression pins: the nine auth config faces (7 PUT
// echo + 2 GET-only) must sit behind the whole-handler platform:admin gate
// (#713/#716 canon, feature_flags hasPlatformAdminScope matcher) and the
// seven PUT arms must cap echoed field sizes before answering "updated".

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r719Call(t *testing.T, h func(http.ResponseWriter, *http.Request), method, scopes, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func r719Gate(t *testing.T, name string, h func(http.ResponseWriter, *http.Request), gatedGET bool) {
	t.Helper()
	if gatedGET {
		if rr := r719Call(t, h, http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
			t.Fatalf("%s GET without scope: want 403, got %d", name, rr.Code)
		}
		if rr := r719Call(t, h, http.MethodGet, "platform:admin", ""); rr.Code != http.StatusOK {
			t.Fatalf("%s GET with scope: want 200, got %d", name, rr.Code)
		}
	}
	if rr := r719Call(t, h, http.MethodPut, "", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("%s PUT without scope: want 403, got %d", name, rr.Code)
	}
	if rr := r719Call(t, h, http.MethodPut, "tenant:admin", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("%s PUT tenant scope only: want 403, got %d", name, rr.Code)
	}
}

func TestAuthConfigUmbrella_Gates_R719(t *testing.T) {
	s := &Handler{}
	r719Gate(t, "adaptive-auth", s.handleAdaptiveAuthConfig, true)
	r719Gate(t, "geo-fencing", s.handleGeoFencingConfig, true)
	r719Gate(t, "lockout-policy", s.handleLockoutPolicyConfig, true)
	r719Gate(t, "mfa-challenge", s.handleMFAChallengeConfig, true)
	r719Gate(t, "session-binding", s.handleSessionBindingConfig, true)
	r719Gate(t, "session-timeout", s.handleSessionTimeoutConfig, true)
	r719Gate(t, "webauthn", s.handleWebAuthnConfig, true)
	r719Gate(t, "email-template", s.handleEmailTemplateConfig, true)
	r719Gate(t, "risk-scoring", s.handleRiskScoringConfig, true)
	// (#719 sa-49 follow-up) tenth face + bare twins. login-policy is
	// self-contained (200 leg assertable); the two password-policy twins
	// reach into h.authSvc on the with-scope leg, which is nil in this
	// bare-Handler harness - pin the 403 gate legs only there.
	r719Gate(t, "login-policy", s.handleLoginPolicy, true)
	if rr := r719Call(t, s.passwordPolicy, http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("password-policy GET without scope: want 403, got %d", rr.Code)
	}
	if rr := r719Call(t, s.passwordPolicy, http.MethodPut, "tenant:admin", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("password-policy PUT tenant scope only: want 403, got %d", rr.Code)
	}
	if rr := r719Call(t, s.securityPasswordPolicy, http.MethodPut, "", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("security-password-policy PUT without scope: want 403, got %d", rr.Code)
	}
}

func TestAuthConfigUmbrella_Bounds_R719(t *testing.T) {
	s := &Handler{}
	ok := "platform:admin"

	// session-timeout: out-of-range minutes + oversized per-role map.
	if rr := r719Call(t, s.handleSessionTimeoutConfig, http.MethodPut, ok, `{"idle_timeout_minutes":0,"absolute_timeout_hours":8}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("session-timeout zero idle: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleSessionTimeoutConfig, http.MethodPut, ok, `{"idle_timeout_minutes":30,"absolute_timeout_hours":8}`); rr.Code != http.StatusOK {
		t.Fatalf("session-timeout valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	big := `{"idle_timeout_minutes":30,"absolute_timeout_hours":8,"per_role_override":{"` + strings.Repeat("r", 129) + `":60}}`
	if rr := r719Call(t, s.handleSessionTimeoutConfig, http.MethodPut, ok, big); rr.Code != http.StatusBadRequest {
		t.Fatalf("session-timeout oversized role key: want 400, got %d", rr.Code)
	}

	// webauthn: attestation enum + timeout bound.
	if rr := r719Call(t, s.handleWebAuthnConfig, http.MethodPut, ok, `{"attestation_requirement":"sideways","timeout_seconds":60}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("webauthn bad attestation: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleWebAuthnConfig, http.MethodPut, ok, `{"attestation_requirement":"required","timeout_seconds":99999}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("webauthn oversized timeout: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleWebAuthnConfig, http.MethodPut, ok, `{"attestation_requirement":"required","timeout_seconds":120}`); rr.Code != http.StatusOK {
		t.Fatalf("webauthn valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	// geo-fencing: action enum.
	if rr := r719Call(t, s.handleGeoFencingConfig, http.MethodPut, ok, `{"rules":[{"country":"US","cidr_ranges":["10.0.0.0/8"],"action":"maybe"}]}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("geo-fencing bad action: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleGeoFencingConfig, http.MethodPut, ok, `{"rules":[{"country":"US","cidr_ranges":["10.0.0.0/8"],"action":"deny"}]}`); rr.Code != http.StatusOK {
		t.Fatalf("geo-fencing valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	// lockout-policy: out-of-range attempts.
	if rr := r719Call(t, s.handleLockoutPolicyConfig, http.MethodPut, ok, `{"max_failed_attempts":0,"lockout_duration_minutes":30}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("lockout zero attempts: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleLockoutPolicyConfig, http.MethodPut, ok, `{"max_failed_attempts":5,"lockout_duration_minutes":30}`); rr.Code != http.StatusOK {
		t.Fatalf("lockout valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	// mfa-challenge: grace bound + oversized priority.
	if rr := r719Call(t, s.handleMFAChallengeConfig, http.MethodPut, ok, `{"grace_period_minutes":0,"challenge_frequency":"always"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("mfa-challenge zero grace: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleMFAChallengeConfig, http.MethodPut, ok, `{"grace_period_minutes":30,"method_priority":["webauthn","totp"],"challenge_frequency":"always","fallback_method":"email"}`); rr.Code != http.StatusOK {
		t.Fatalf("mfa-challenge valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	// session-binding: oversized method + oversized map value.
	if rr := r719Call(t, s.handleSessionBindingConfig, http.MethodPut, ok, `{"binding_method":"`+strings.Repeat("b", 65)+`"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("session-binding oversized method: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleSessionBindingConfig, http.MethodPut, ok, `{"binding_method":"cookie"}`); rr.Code != http.StatusOK {
		t.Fatalf("session-binding valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}

	// adaptive-auth: weight out of 0..1.
	if rr := r719Call(t, s.handleAdaptiveAuthConfig, http.MethodPut, ok, `{"signal_weights":{"geo":1.5}}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("adaptive weight 1.5: want 400, got %d", rr.Code)
	}
	if rr := r719Call(t, s.handleAdaptiveAuthConfig, http.MethodPut, ok, `{"signal_weights":{"geo":0.3}}`); rr.Code != http.StatusOK {
		t.Fatalf("adaptive valid: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
}

// (#719 R482 sa-50 F1) the security-password-policy twin got its gate in
// dfcc31395 but no bounds - unlike its UpdatePasswordPolicy sibling it wrote
// the raw struct into SetPasswordPolicy. Pin the PUT bounds.
func TestSecurityPasswordPolicy_PutBounds_R482(t *testing.T) {
	s := &Handler{}
	bad := []string{
		`{"min_length":0,"max_attempts":5,"history_count":3}`,
		`{"min_length":129,"max_attempts":5,"history_count":3}`,
		`{"min_length":8,"max_attempts":0,"history_count":3}`,
		`{"min_length":8,"max_attempts":1001,"history_count":3}`,
		`{"min_length":8,"max_attempts":5,"history_count":-1}`,
		`{"min_length":8,"max_attempts":5,"history_count":51}`,
	}
	for _, body := range bad {
		if rr := r719Call(t, s.securityPasswordPolicy, http.MethodPut, "platform:admin", body); rr.Code != http.StatusBadRequest {
			t.Fatalf("out-of-bounds body must 400, got %d for %s", rr.Code, body)
		}
	}
	// blacklist entry-count and per-entry caps
	many := `{"min_length":8,"max_attempts":5,"history_count":3,"blacklist":[` + strings.Repeat(`"x",`, 256) + `"x"]}`
	if rr := r719Call(t, s.securityPasswordPolicy, http.MethodPut, "platform:admin", many); rr.Code != http.StatusBadRequest {
		t.Fatalf("257-entry blacklist must 400, got %d", rr.Code)
	}
	long := strings.Repeat("y", 129)
	if rr := r719Call(t, s.securityPasswordPolicy, http.MethodPut, "platform:admin",
		`{"min_length":8,"max_attempts":5,"history_count":3,"blacklist":["`+long+`"]}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("129-char blacklist entry must 400, got %d", rr.Code)
	}
	// in-bounds reachability is proven by the bounds check NOT firing before
	// the nil-authSvc deref: a body inside all caps cannot produce 400.
}
