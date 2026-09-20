package server

import (
	"context"
	"testing"
)

// (#175 R70) Regression: DPoP binding must be WRITE-ONCE. The old
// BindTokenToDPoP unconditionally overwrote the binding, so a thief holding
// a stolen DPoP-bound token could re-bind it to their own key via
// /token/dpop-bind, defeating RFC 9449 sender-constraining.
func TestDPoPBind_WriteOnce(t *testing.T) {
	token := "dpop-write-once-test-token"
	// Clean slate for the shared sync.Map.
	dpopCache.Delete(token)

	if !TryBindTokenToDPoP(context.Background(), token, "jkt-original") {
		t.Fatal("first bind must succeed")
	}
	if TryBindTokenToDPoP(context.Background(), token, "jkt-attacker") {
		t.Fatal("re-bind to a DIFFERENT key must be rejected (write-once)")
	}
	if !TryBindTokenToDPoP(context.Background(), token, "jkt-original") {
		t.Fatal("idempotent re-bind with the SAME key must succeed")
	}
	if got := CheckTokenDPoPBinding(context.Background(), token); got != "jkt-original" {
		t.Fatalf("binding must remain the original jkt, got %q", got)
	}
	dpopCache.Delete(token)
}
