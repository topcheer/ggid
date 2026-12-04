package server

import (
	"reflect"
	"testing"
)

// TestParseWebAuthnDBConfig_ProductionShape: the value stored by the admin
// MFA settings page in sys_config.webauthn_config (value column, JSON text).
func TestParseWebAuthnDBConfig_ProductionShape(t *testing.T) {
	cfg, ok := parseWebAuthnDBConfig([]byte(`{"rp_id":"ggid.dev","rp_name":"GGID Platform","rp_origins":["https://console.ggid.dev","https://auth.ggid.dev"]}`))
	if !ok {
		t.Fatal("expected ok for production shape")
	}
	if cfg.RPID != "ggid.dev" || cfg.RPName != "GGID Platform" {
		t.Fatalf("RPID/Name = %q/%q", cfg.RPID, cfg.RPName)
	}
	want := []string{"https://console.ggid.dev", "https://auth.ggid.dev"}
	if !reflect.DeepEqual(cfg.RPOrigins, want) {
		t.Fatalf("RPOrigins = %v, want %v", cfg.RPOrigins, want)
	}

	for name, raw := range map[string]string{
		"invalid json": `{not json`,
		"empty object": `{}`,
		"empty body":   ``,
	} {
		if _, ok := parseWebAuthnDBConfig([]byte(raw)); ok {
			t.Errorf("%s: expected ok=false for %q", name, raw)
		}
	}
}

// TestSetPool_LatePoolAppliesWebAuthnDBConfig reproduces the cmd/auth wiring:
// New() builds the WebAuthn handler with env/default origins and the pool is
// injected afterwards. Before the fix the admin-configured origins were never
// applied, so passkey ceremonies from the console origin failed with
// "Error validating origin" -> SECURITY_ERROR "Security verification failed".
func TestSetPool_LatePoolAppliesWebAuthnDBConfig(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "ggid.dev")
	t.Setenv("WEBAUTHN_RP_NAME", "GGID Platform")
	h := New(nil) // no pool yet, exactly like cmd/auth
	if h.waHandler == nil {
		t.Fatal("waHandler not constructed")
	}
	const consoleOrigin = "https://console.ggid.dev"
	for _, o := range h.waHandler.RPOrigins() {
		if o == consoleOrigin {
			t.Fatalf("precondition: %q already allowed by %v", consoleOrigin, h.waHandler.RPOrigins())
		}
	}

	cfg, ok := parseWebAuthnDBConfig([]byte(`{"rp_id":"ggid.dev","rp_origins":["https://console.ggid.dev","https://auth.ggid.dev"]}`))
	if !ok {
		t.Fatal("parse failed")
	}
	h.applyWebAuthnDBConfig(cfg)

	want := []string{consoleOrigin, "https://auth.ggid.dev"}
	if got := h.waHandler.RPOrigins(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RPOrigins = %v, want %v", got, want)
	}
	if h.waHandler.RPID() != "ggid.dev" {
		t.Fatalf("RPID = %q, want ggid.dev", h.waHandler.RPID())
	}
}

// TestSetPool_DeadPoolKeepsDefaults: SetPool must stay safe when the DB is
// unreachable (no row / no connection) and keep the env/default origins.
func TestSetPool_DeadPoolKeepsDefaults(t *testing.T) {
	t.Setenv("WEBAUTHN_RP_ID", "ggid.dev")
	h := New(nil)
	before := append([]string(nil), h.waHandler.RPOrigins()...)

	h.SetPool(apiKeyDeadPool(t))

	if got := h.waHandler.RPOrigins(); !reflect.DeepEqual(got, before) {
		t.Fatalf("RPOrigins = %v, want unchanged %v", got, before)
	}
	if h.waHandler.RPID() != "ggid.dev" {
		t.Fatalf("RPID = %q, want ggid.dev", h.waHandler.RPID())
	}
}
