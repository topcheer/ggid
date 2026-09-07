package webauthn

import (
	"context"
	"testing"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

// (#383 R188 dead-hook audit, wired R189) the admin allowlist API existed
// while CheckAAGUIDDuringRegistration had zero callers (placebo control).
// These tests pin the new registration-finish guard semantics.
type fakeGate struct {
	got string
	ret bool
}

func (f *fakeGate) IsApproved(_ context.Context, aaguid string) bool {
	f.got = aaguid
	return f.ret
}

func TestCredentialAAGUID_Formatting(t *testing.T) {
	full := make([]byte, 16)
	for i := range full {
		full[i] = byte(i + 1)
	}
	if got := credentialAAGUID(full); got != uuid.UUID(full).String() {
		t.Fatalf("16 non-zero bytes must format as UUID, got %q", got)
	}
	zeros := make([]byte, 16)
	if got := credentialAAGUID(zeros); got != "" {
		t.Fatalf("all-zero AAGUID (none attested) must be empty, got %q", got)
	}
	if got := credentialAAGUID([]byte{1, 2, 3}); got != "" {
		t.Fatalf("short AAGUID must be empty, got %q", got)
	}
	if got := credentialAAGUID(nil); got != "" {
		t.Fatalf("nil AAGUID must be empty, got %q", got)
	}
}

func TestAAGUIDApproved_GateSemantics(t *testing.T) {
	cred := &webauthn.Credential{Authenticator: webauthn.Authenticator{AAGUID: make([]byte, 16)}}
	cred.Authenticator.AAGUID[15] = 9 // non-zero -> formatted UUID

	// nil gate = allow (pre-wiring deployments unaffected)
	if !(&Handler{}).aaguidApproved(context.Background(), cred) {
		t.Fatal("nil gate must allow")
	}
	// nil credential = allow
	h := &Handler{aaguidGate: &fakeGate{ret: false}}
	if !h.aaguidApproved(context.Background(), nil) {
		t.Fatal("nil credential must allow")
	}
	// gate consulted with formatted AAGUID; deny propagates
	g := &fakeGate{ret: false}
	if h2 := (&Handler{aaguidGate: g}); h2.aaguidApproved(context.Background(), cred) {
		t.Fatal("deny must propagate")
	}
	if g.got != uuid.UUID(cred.Authenticator.AAGUID).String() {
		t.Fatalf("gate must receive formatted UUID, got %q", g.got)
	}
	// allow propagates
	h3 := &Handler{aaguidGate: &fakeGate{ret: true}}
	if !h3.aaguidApproved(context.Background(), cred) {
		t.Fatal("approve must propagate")
	}
}
