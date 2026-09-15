package hierarchy

// (R482 sa-51 F3) sentinel pin: "not configured" must classify via errors.Is,
// not by matching message text. A wording change must not silently disable
// the auth-side degraded-vs-unconfigured classification again.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestErrNoConfig_Sentinel_R482(t *testing.T) {
	if !errors.Is(ErrNoConfig, ErrNoConfig) {
		t.Fatal("sentinel must match itself")
	}
	wrapped := context.Canceled
	if errors.Is(ErrNoConfig, wrapped) {
		t.Fatal("sentinel must not match unrelated errors")
	}

	// The lookup error path (no row anywhere, no default supplied) wraps
	// the sentinel: classify by errors.Is, never by substring.
	err := func() error {
		// mimic the exact wrap shape used at the code-default fallthrough
		return errNoConfigForKey("password_policy")
	}()
	if !errors.Is(err, ErrNoConfig) {
		t.Fatalf("wrapped no-config error must satisfy errors.Is: %v", err)
	}
	_ = uuid.Nil
}
