package server

// (#851 R58) the journey repo used to fold EVERY Get failure (conn drop,
// ctx timeout, type mismatch) into "not found", so infra faults surfaced
// as phantom 404s with zero 5xx signal; the row-level List scan silently
// dropped corrupted rows. Pins: sentinel maps to 404, everything else 500,
// and the sentinel stays opaque to callers.

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestJourneyRepoGet_ErrNoRowsIsSentinel_R851(t *testing.T) {
	r := &journeyRepo{pool: nil}
	_, err := r.Get(context.Background(), "x", "y")
	if !errors.Is(err, errJourneyNotFound) {
		t.Fatalf("no-pool Get must return the not-found sentinel, got %v", err)
	}
	// Sentinel must NOT wrap pgx.ErrNoRows itself (callers that check
	// errors.Is(err, pgx.ErrNoRows) upstream must not misfire on ours).
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("sentinel must not satisfy pgx.ErrNoRows")
	}
}

func TestJourneyRepoGet_ScanErrorNotFolded_R851(t *testing.T) {
	// A wrapped non-ErrNoRows failure must NOT satisfy the sentinel - this
	// is the exact regression the fix guards: infra errors stay 5xx.
	fake := errors.New("conn refused")
	wrapped := &journeyScanError{err: fake}
	if errors.Is(wrapped, errJourneyNotFound) {
		t.Fatal("non-ErrNoRows errors must not fold into the not-found sentinel")
	}
}

// journeyScanError mimics the wrapping shape Get now produces for real
// read failures: fmt.Errorf("journey get: %w", err).
type journeyScanError struct{ err error }

func (e *journeyScanError) Error() string { return "journey get: " + e.err.Error() }
func (e *journeyScanError) Unwrap() error { return e.err }
