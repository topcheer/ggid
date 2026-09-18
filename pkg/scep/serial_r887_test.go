package scep

// (#887 R28) pins: device-certificate serials must be unique per CA across
// restarts and replicas. The old process-local counter reset to zero on
// every NewCA, so a revoke-by-serial cascaded to innocent devices and
// Validate read an arbitrary row.

import (
	"context"
	"testing"
)

func TestCA_SerialUniqueAcrossRestart_R887(t *testing.T) {
	ctx := context.Background()

	// Instance 1 ("process A") issues a certificate.
	ca1, err := NewCA(nil)
	if err != nil {
		t.Fatal(err)
	}
	cert1, err := ca1.Issue(ctx, "dev-restart-a", "user-a")
	if err != nil {
		t.Fatal(err)
	}

	// A fresh CA simulates a restart (or a second replica): the old
	// counter reset to zero and reissued the SAME serials.
	ca2, err := NewCA(nil)
	if err != nil {
		t.Fatal(err)
	}
	cert2, err := ca2.Issue(ctx, "dev-restart-b", "user-b")
	if err != nil {
		t.Fatal(err)
	}
	if cert1.Serial.String() == cert2.Serial.String() {
		t.Fatalf("serial reused across restart: %s", cert1.Serial)
	}

	// Many issues within one instance must also stay unique.
	seen := map[string]bool{cert1.Serial.String(): true}
	for i := 0; i < 100; i++ {
		c, err := ca1.Issue(ctx, "dev-many", "user-a")
		if err != nil {
			t.Fatal(err)
		}
		s := c.Serial.String()
		if seen[s] {
			t.Fatalf("duplicate serial within instance: %s", s)
		}
		seen[s] = true
	}
	if len(seen) != 101 {
		t.Fatalf("expected 101 unique serials, got %d", len(seen))
	}
}
