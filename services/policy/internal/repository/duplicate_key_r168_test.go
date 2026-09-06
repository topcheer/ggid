package repository

// (#357 R168) regression: duplicate-key (pg 23505) on the bare-INSERT Create
// paths used to surface as ErrInternal -> HTTP 500. isDuplicateKey + the
// errors.AlreadyExists mapping (-> 409 per pkg/errors api_error.go:28) now
// give concurrent duplicate role/permission creates the right contract.

import (
	stderrors "errors"
	"testing"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsDuplicateKey(t *testing.T) {
	dup := &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint"}
	other := &pgconn.PgError{Code: "23503", Message: "foreign key violation"}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"23505 unique violation", dup, true},
		{"wrapped 23505", stderrors.Join(dup), true}, // errors.As unwraps Join
		{"23503 fk violation", other, false},
		{"plain error", stderrors.New("boom"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDuplicateKey(tc.err); got != tc.want {
				t.Fatalf("isDuplicateKey(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestDuplicateKeyMapsTo409(t *testing.T) {
	// The exact error shape Create returns on 23505.
	apiErr := errors.AlreadyExists("role", "admin")
	if status := errors.CodeToHTTPStatus(apiErr.Code); status != 409 {
		t.Fatalf("AlreadyExists must map to 409, got %d", status)
	}
}
