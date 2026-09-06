package repository

import (
	stderrors "errors"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// isDuplicateKey (#357 R168) reports a PostgreSQL unique violation (23505).
// Precedent: identity pg_repo.go:50. Used by the bare-INSERT Create paths -
// they return QueryRow errors directly and never pass through mapErr, so a
// duplicate key surfaced as ErrInternal -> HTTP 500 instead of 409.
func isDuplicateKey(err error) bool {
	var pgErr *pgconn.PgError
	return stderrors.As(err, &pgErr) && pgErr.Code == "23505"
}

// mapErr translates pgx errors into GGID errors.
func mapErr(err error, resource, id string) error {
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errors.NotFound(resource, id)
	}
	return errors.Wrap(errors.ErrInternal, "database error", err)
}

// notFound is a shorthand for the common not-found error.
func notFound(resource, id string) error {
	return errors.NotFound(resource, id)
}
