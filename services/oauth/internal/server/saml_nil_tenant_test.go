package server

// (#678 R61) SAML ACS tenant resolution fail-closes on missing/malformed
// X-Tenant-ID instead of minting uuid.Nil-tenant bearer tokens (sa-15 F1).

import (
	"testing"

	"github.com/google/uuid"
)

func TestSAMLACSTenant_FailClosed_R61(t *testing.T) {
	for _, bad := range []string{"", "not-a-uuid", uuid.Nil.String()} {
		if _, err := samlACSTenant(bad); err == nil {
			t.Fatalf("samlACSTenant(%q) must fail-closed, got nil error", bad)
		}
	}
	good := uuid.New().String()
	id, err := samlACSTenant(good)
	if err != nil || id == uuid.Nil {
		t.Fatalf("valid tenant must parse: id=%v err=%v", id, err)
	}
}
