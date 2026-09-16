package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// (#794 R35 companion) fake pool with Beginner support: pins that MigrateUp
// applies each migration's SQL AND records its version inside ONE
// transaction (Commit once per migration), and that a mid-tx failure rolls
// back the apply (no version row, no partial state).

type fakeTxR794 struct {
	pool *fakeBeginnerPoolR794
	err  error // fail the Nth exec
	n    int
}

func (t *fakeTxR794) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	t.n++
	if t.pool.failOnExec == t.n {
		return CommandTag{}, errors.New("boom")
	}
	t.pool.txExecs = append(t.pool.txExecs, sql)
	return CommandTag{}, nil
}
func (t *fakeTxR794) Commit(ctx context.Context) error {
	t.pool.commits++
	return nil
}
func (t *fakeTxR794) Rollback(ctx context.Context) error { t.pool.rollbacks++; return nil }

type fakeBeginnerPoolR794 struct {
	legacyPoolR794
	failOnExec int // 1-based exec index inside the tx that should fail
	txExecs    []string
	commits    int
	rollbacks  int
}

type legacyPoolR794 struct{}

func (p *legacyPoolR794) Query(ctx context.Context, sql string, args ...any) (Rows, error) { return nil, nil }
func (p *legacyPoolR794) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return fakeRowR794{}
}

type fakeRowR794 struct{}

// COALESCE(MAX(version),0) always yields a row: fresh-install Scan writes 0.
func (fakeRowR794) Scan(dest ...any) error {
	if len(dest) > 0 {
		if vp, ok := dest[0].(*int); ok {
			*vp = 0
		}
	}
	return nil
}
func (p *legacyPoolR794) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	return CommandTag{}, nil
}
func (p *legacyPoolR794) Close()                 {}
func (p *legacyPoolR794) Driver() DBDriver       { return DriverPostgres }
func (p *fakeBeginnerPoolR794) Begin(ctx context.Context) (Tx, error) {
	return &fakeTxR794{pool: p}, nil
}

func writeMigDirR794(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "0001_init.up.sql"), []byte("CREATE TABLE t1();"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMigrateUp_AtomicApplyAndRecord_R794(t *testing.T) {
	p := &fakeBeginnerPoolR794{}
	n, err := MigrateUp(context.Background(), p, writeMigDirR794(t))
	if err != nil || n != 1 {
		t.Fatalf("applied=%d err=%v", n, err)
	}
	if p.commits != 1 {
		t.Fatalf("expected 1 commit (one tx for apply+record), got %d", p.commits)
	}
	if len(p.txExecs) != 2 {
		t.Fatalf("expected 2 tx execs (migration SQL + version INSERT), got %d", len(p.txExecs))
	}
}

func TestMigrateUp_TxFailureRollsBackBoth_R794(t *testing.T) {
	// fail the SECOND in-tx exec (the version INSERT): the migration SQL
	// must roll back with it - exactly the split-brain the old two-Exec
	// path allowed to persist.
	p := &fakeBeginnerPoolR794{failOnExec: 2}
	_, err := MigrateUp(context.Background(), p, writeMigDirR794(t))
	if err == nil {
		t.Fatal("expected error")
	}
	if p.commits != 0 {
		t.Fatalf("no commit expected on failure, got %d", p.commits)
	}
	if p.rollbacks != 1 {
		t.Fatalf("expected rollback, got %d", p.rollbacks)
	}
	if len(p.txExecs) != 1 {
		t.Fatalf("version INSERT must not survive in tx log, got %d execs", len(p.txExecs))
	}
}
