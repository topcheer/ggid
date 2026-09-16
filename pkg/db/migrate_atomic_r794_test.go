package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// (#794 R35 companion) fake pool with Beginner support: pins that MigrateUp
// applies each migration's SQL AND records its version inside ONE
// transaction (Commit once per migration), and that a mid-tx failure rolls
// back the apply (no version row, no partial state).

type fakeTxR794 struct {
	pool *fakeBeginnerPoolR794
	err   error // fail the Nth exec
	n     int
	isLock bool // R36: the held-open advisory lock tx
}

func (t *fakeTxR794) Exec(ctx context.Context, sql string, args ...any) (CommandTag, error) {
	t.n++
	if strings.Contains(sql, "pg_advisory_xact_lock") {
		t.isLock = true // first exec of the lock tx marks it
		t.pool.lockTxBegun++
		return CommandTag{}, nil
	}
	if t.pool.failOnExec == t.n && !t.isLock {
		return CommandTag{}, errors.New("boom")
	}
	if !t.isLock {
		t.pool.txExecs = append(t.pool.txExecs, sql)
	}
	return CommandTag{}, nil
}
func (t *fakeTxR794) Commit(ctx context.Context) error {
	if !t.isLock {
		t.pool.commits++
	} else {
		t.pool.lockTxEnded++
	}
	return nil
}
func (t *fakeTxR794) Rollback(ctx context.Context) error {
	if !t.isLock {
		t.pool.rollbacks++
	} else {
		t.pool.lockTxEnded++
	}
	return nil
}

type fakeBeginnerPoolR794 struct {
	legacyPoolR794
	failOnExec  int // 1-based exec index inside the tx that should fail
	txExecs     []string
	commits     int
	rollbacks   int
	lockTxBegun int // R36: dedicated lock tx instrumentation
	lockTxEnded int
	curVersion  int // what GetMigrationVersion reports
}

type legacyPoolR794 struct{}

func (p *legacyPoolR794) Query(ctx context.Context, sql string, args ...any) (Rows, error) { return nil, nil }
func (p *fakeBeginnerPoolR794) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return fakeRowR794{v: p.curVersion}
}

type fakeRowR794 struct{ v int }

// COALESCE(MAX(version),0) always yields a row: Scan writes the pool's
// reported version (default 0 = fresh install).
func (r fakeRowR794) Scan(dest ...any) error {
	if len(dest) > 0 {
		if vp, ok := dest[0].(*int); ok {
			*vp = r.v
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

// (#794 R36) down migrations are atomic too: down SQL + version-record
// DELETE in one tx (commit once, two execs), and the advisory lock runs on
// a dedicated held-open tx that never pollutes the apply stats.
func TestMigrateDown_AtomicRollbackAndDelete_R36(t *testing.T) {
	p := &fakeBeginnerPoolR794{}
	// pretend version 1 is applied so MigrateDown picks it up
	dir := writeMigDirR794(t)
	if err := os.WriteFile(filepath.Join(dir, "0001_init.down.sql"), []byte("DROP TABLE t1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.curVersion = 1 // migration 1 is applied
	n, err := MigrateDown(context.Background(), p, dir, 1)
	if err != nil || n != 1 {
		t.Fatalf("rolled back=%d err=%v", n, err)
	}
	if p.commits != 1 {
		t.Fatalf("expected 1 commit for down tx, got %d", p.commits)
	}
	if len(p.txExecs) != 2 {
		t.Fatalf("expected 2 tx execs (down SQL + version DELETE), got %d", len(p.txExecs))
	}
}

// (#794 R36) the advisory lock is connection-affine: acquireMigrationLock
// must BEGIN a dedicated tx, take pg_advisory_xact_lock in it, and the
// release func must end that tx (rollback) - never a bare unlock Exec on
// the pool (which could land on a different connection).
func TestMigrateLock_ConnectionAffine_R36(t *testing.T) {
	p := &fakeBeginnerPoolR794{}
	release, err := acquireMigrationLock(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if p.lockTxBegun == 0 {
		t.Fatal("lock did not begin a dedicated tx (connection-affine requirement)")
	}
	release()
	if p.lockTxEnded == 0 {
		t.Fatal("release func did not end the lock tx - lock would leak until pool close")
	}
}
