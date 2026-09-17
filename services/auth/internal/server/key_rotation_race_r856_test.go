package server

// (#856 R60) companion pins: the double-active race fix. The unique index
// itself is verified end-to-end by the docker PG replay of migration 074;
// what unit tests can pin is the INSERT-failure classification - a 23505
// from uq_key_rotation_active must surface as the conflict sentinel (so
// the handler answers 409), while every other DB error passes through.

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestClassifyRotateInsertErr_UniqueViolation_R856(t *testing.T) {
	err := classifyRotateInsertErr(&pgconn.PgError{Code: "23505", Message: "duplicate key"})
	if !errors.Is(err, errKeyRotationConflict) {
		t.Fatalf("23505 must classify as the conflict sentinel, got %v", err)
	}
}

func TestClassifyRotateInsertErr_OtherErrorsPassThrough_R856(t *testing.T) {
	// Non-unique violations (e.g. 42703 column missing, conn errors) must
	// NOT be masked as conflicts - they stay infra errors for the 500 path.
	for _, raw := range []error{
		&pgconn.PgError{Code: "42703", Message: "column does not exist"},
		errors.New("conn refused"),
	} {
		got := classifyRotateInsertErr(raw)
		if !errors.Is(got, raw) {
			t.Fatalf("non-23505 error must pass through unchanged, got %v", got)
		}
		if errors.Is(got, errKeyRotationConflict) {
			t.Fatalf("non-23505 error must not become a conflict, got %v", got)
		}
	}
}
