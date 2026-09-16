package middleware

// (#786 V4/V5 R32) companions: validator Close idempotency + StopJTICleanup
// lives in the auth service package (its own test there).

import (
	"context"
	"testing"
)

// Close must be idempotent and must stop the janitor: previously the type had
// no Close at all (janitor goroutine + pool leaked until process exit).
func TestDBAPIKeyValidator_CloseIdempotent(t *testing.T) {
	// pgxpool.New is lazy (no dial until first Acquire), so a well-formed
	// but unreachable DSN constructs fine.
	v := NewDBAPIKeyValidator(context.Background(), "postgres://u:p@127.0.0.1:1/ggid")
	if v == nil {
		t.Fatal("validator unexpectedly nil for non-empty DSN")
	}
	v.Close()
	v.Close() // must not panic (sync.Once)
	select {
	case <-v.janitorCtx.Done():
	default:
		t.Fatal("janitor ctx not cancelled after Close")
	}
}
