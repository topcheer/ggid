package webauthn

import (
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
)

// TestApplyRPConfig_OverridesDefaultOrigins: the auth server constructs the
// handler with the built-in default origins and injects the DB pool afterwards.
// The admin-configured origins (sys_config.webauthn_config) must become the
// effective RPOrigins, otherwise every ceremony from the console origin fails
// the library's origin check with "Error validating origin" (SECURITY_ERROR).
func TestApplyRPConfig_OverridesDefaultOrigins(t *testing.T) {
	h, err := NewHandler("ggid.dev", "GGID Platform", nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	const consoleOrigin = "https://console.ggid.dev"
	if protocol.IsOriginInHaystack(consoleOrigin, h.RPOrigins()) {
		t.Fatalf("precondition: %q unexpectedly allowed by default origins %v", consoleOrigin, h.RPOrigins())
	}

	dbOrigins := []string{consoleOrigin, "https://auth.ggid.dev"}
	h.ApplyRPConfig("", "", dbOrigins)

	if got := h.RPOrigins(); len(got) != 2 || got[0] != consoleOrigin || got[1] != "https://auth.ggid.dev" {
		t.Fatalf("RPOrigins = %v, want %v", got, dbOrigins)
	}
	// Same check the library runs inside protocol.ParsedCredentialCreationData.Verify().
	fqo, err := protocol.FullyQualifiedOrigin(consoleOrigin)
	if err != nil {
		t.Fatalf("FullyQualifiedOrigin: %v", err)
	}
	if !protocol.IsOriginInHaystack(fqo, h.wbn.Config.RPOrigins) {
		t.Fatalf("console origin %q still rejected after ApplyRPConfig", fqo)
	}
	// ROR advertisement (WA-11) must stay in sync with the enforced origins.
	if len(h.origins) != 2 || h.origins[0] != consoleOrigin {
		t.Fatalf("h.origins = %v, want %v", h.origins, dbOrigins)
	}
}

// TestApplyRPConfig_UpdatesRPIDAndKeepsEmptyValues: non-empty fields are
// applied, empty ones keep the current setting.
func TestApplyRPConfig_UpdatesRPIDAndKeepsEmptyValues(t *testing.T) {
	h, err := NewHandler("localhost", "Local", nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	defaults := append([]string(nil), h.RPOrigins()...)

	h.ApplyRPConfig("ggid.dev", "GGID Platform", nil)
	if h.RPID() != "ggid.dev" || h.wbn.Config.RPDisplayName != "GGID Platform" {
		t.Fatalf("RPID/Name = %q/%q, want ggid.dev/GGID Platform", h.RPID(), h.wbn.Config.RPDisplayName)
	}
	if got := h.RPOrigins(); len(got) != len(defaults) {
		t.Fatalf("RPOrigins changed to %v with empty input, want %v", got, defaults)
	}

	h.ApplyRPConfig("", "", nil)
	if h.RPID() != "ggid.dev" {
		t.Fatalf("RPID reset to %q by empty input", h.RPID())
	}
}
