package repository

// (#212 R83) regressions: the token-family store must never overwrite real
// family history with a record rebuilt from a failed read - get() treats
// ErrNoRows as "fresh family" and every other error aborts the write.

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type famRow struct{ err error }

func (r famRow) Scan(dest ...any) error { return r.err }

// famPool fakes familyStorePool: reads answered by readErr, Exec captured.
type famPool struct {
	readErr error
	execSQL []string
}

func (p *famPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return famRow{err: p.readErr}
}
func (p *famPool) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	p.execSQL = append(p.execSQL, strings.TrimSpace(sql))
	return pgconn.NewCommandTag(""), nil
}

func TestPGTokenFamilyStore_ReadErrorNeverOverwrites(t *testing.T) {
	store := &PGTokenFamilyStore{pool: &famPool{
		readErr: stderrors.New("connection refused (simulated)"),
	}}

	if err := store.RegisterRotation(context.Background(), "fam-1", "old-1", "new-1"); err == nil {
		t.Fatal("#212: RegisterRotation must return the read error")
	}
	if err := store.MarkTheft(context.Background(), "fam-1"); err == nil {
		t.Fatal("#212: MarkTheft must return the read error")
	}
	if fp, ok := store.pool.(*famPool); ok && len(fp.execSQL) != 0 {
		t.Fatalf("#212: no put() may run after a failed read, got %d Exec calls", len(fp.execSQL))
	}
}

func TestPGTokenFamilyStore_NoRowsMeansFreshFamily(t *testing.T) {
	fp := &famPool{readErr: pgx.ErrNoRows}
	store := &PGTokenFamilyStore{pool: fp}

	if err := store.RegisterRotation(context.Background(), "fam-2", "old-2", "new-2"); err != nil {
		t.Fatalf("#212: ErrNoRows is a legitimate fresh family, RegisterRotation must succeed: %v", err)
	}
	if len(fp.execSQL) != 1 || !strings.Contains(fp.execSQL[0], "oauth_token_families") {
		t.Fatalf("#212: expected exactly one put(), got %v", fp.execSQL)
	}
}
