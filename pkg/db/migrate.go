package db

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Migration represents a single database migration.
type Migration struct {
	Version  int
	Name     string
	UpFile   string
	DownFile string
}

// MigrationStatus represents the status of a migration.
type MigrationStatus struct {
	Version   int       `json:"version"`
	Name      string    `json:"name"`
	Applied   bool      `json:"applied"`
	AppliedAt time.Time `json:"applied_at,omitempty"`
}

// EnsureMigrationsTable creates the schema_migrations table if it doesn't exist.
func EnsureMigrationsTable(ctx context.Context, p Pool) error {
	var query string
	switch p.Driver() {
	case DriverPostgres:
		query = `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`
	case DriverMySQL:
		query = `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INT PRIMARY KEY,
			applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`
	case DriverSQLite:
		query = `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`
	default:
		return fmt.Errorf("unsupported driver: %s", p.Driver())
	}
	_, err := p.Exec(ctx, query)
	return err
}

// GetMigrationVersion returns the highest applied migration version.
// Returns 0 if no migrations have been applied.
func GetMigrationVersion(ctx context.Context, p Pool) (int, error) {
	if err := EnsureMigrationsTable(ctx, p); err != nil {
		return 0, err
	}
	var version int
	err := p.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	return version, err
}

// LoadMigrations reads migration files from the given directory.
// Files should be named: 0001_name.up.sql / 0001_name.down.sql
func LoadMigrations(migrationsDir string) ([]Migration, error) {
	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}

	migrationMap := make(map[int]*Migration)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		name := entry.Name()
		var version int
		var migName string
		var isUp bool

		if strings.HasSuffix(name, ".up.sql") {
			isUp = true
			base := strings.TrimSuffix(name, ".up.sql")
			parts := strings.SplitN(base, "_", 2)
			if len(parts) < 2 {
				continue
			}
			_, _ = fmt.Sscanf(parts[0], "%d", &version)
			migName = parts[1]
		} else if strings.HasSuffix(name, ".down.sql") {
			base := strings.TrimSuffix(name, ".down.sql")
			parts := strings.SplitN(base, "_", 2)
			if len(parts) < 2 {
				continue
			}
			_, _ = fmt.Sscanf(parts[0], "%d", &version)
			migName = parts[1]
		} else {
			continue
		}

		mig, ok := migrationMap[version]
		if !ok {
			mig = &Migration{Version: version, Name: migName}
			migrationMap[version] = mig
		}
		fullPath := filepath.Join(migrationsDir, name)
		if isUp {
			mig.UpFile = fullPath
		} else {
			mig.DownFile = fullPath
		}
	}

	var migrations []Migration
	for _, m := range migrationMap {
		migrations = append(migrations, *m)
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})
	return migrations, nil
}

// MigrateUp executes all pending migrations.
// Returns the number of migrations applied.
func MigrateUp(ctx context.Context, p Pool, migrationsDir string) (int, error) {
	if err := EnsureMigrationsTable(ctx, p); err != nil {
		return 0, err
	}

	currentVersion, err := GetMigrationVersion(ctx, p)
	if err != nil {
		return 0, err
	}

	migrations, err := LoadMigrations(migrationsDir)
	if err != nil {
		return 0, err
	}

	applied := 0
	// (#794 R35) each migration used to be two independent Execs (SQL, then
	// the version INSERT): a crash between them left schema changed but the
	// version unrecorded, so replays re-ran non-idempotent SQL; two replicas
	// could also interleave DDL. When the pool supports transactions, take a
	// session advisory lock (PG only) and wrap apply+record in one tx.
	var beginner Beginner
	hasTx := false
	if b, ok := p.(Beginner); ok {
		beginner = b
		hasTx = true
		// (#794 R36) connection-affine lock: the previous pool.Exec session
		// lock could be UNLOCKED from a different pooled connection (silent
		// false return, lock stuck until that connection closed, blocking
		// other migrators). Instead hold an open transaction that took
		// pg_advisory_xact_lock - the lock lives exactly as long as the tx,
		// on one connection, no unlock call needed.
		releaseLock, err := acquireMigrationLock(ctx, p)
		if err != nil {
			return applied, err
		}
		defer releaseLock()
	}
	for _, mig := range migrations {
		if mig.Version <= currentVersion {
			continue
		}
		if mig.UpFile == "" {
			continue
		}

		sql, err := os.ReadFile(mig.UpFile)
		if err != nil {
			return applied, fmt.Errorf("read migration %d: %w", mig.Version, err)
		}

		if hasTx {
			if err := applyMigrationAtomic(ctx, beginner, mig, sql); err != nil {
				return applied, err
			}
		} else {
			// Legacy path for pools without Beginner support.
			if _, err := p.Exec(ctx, string(sql)); err != nil {
				return applied, fmt.Errorf("execute migration %d (%s): %w", mig.Version, mig.Name, err)
			}
			if _, err := p.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, mig.Version); err != nil {
				return applied, fmt.Errorf("record migration %d: %w", mig.Version, err)
			}
		}

		applied++
		currentVersion = mig.Version
		fmt.Printf("  ✓ migration %04d_%s applied\n", mig.Version, mig.Name)
	}

	return applied, nil
}

// MigrateDown rolls back the last N migrations.
// If steps is 0, rolls back all migrations.
func MigrateDown(ctx context.Context, p Pool, migrationsDir string, steps int) (int, error) {
	if err := EnsureMigrationsTable(ctx, p); err != nil {
		return 0, err
	}

	currentVersion, err := GetMigrationVersion(ctx, p)
	if err != nil {
		return 0, err
	}
	if currentVersion == 0 {
		return 0, nil
	}

	migrations, err := LoadMigrations(migrationsDir)
	if err != nil {
		return 0, err
	}

	// Sort descending for rollback
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version > migrations[j].Version
	})

	rolledBack := 0
	// (#794 R36) same Beginner detection + advisory lock as MigrateUp.
	var beginner Beginner
	if b, ok := p.(Beginner); ok {
		beginner = b
		releaseLock, err := acquireMigrationLock(ctx, p)
		if err != nil {
			return 0, err
		}
		defer releaseLock()
	}
	for _, mig := range migrations {
		if mig.Version > currentVersion {
			continue
		}
		if steps > 0 && rolledBack >= steps {
			break
		}
		if mig.DownFile == "" {
			continue
		}

		sql, err := os.ReadFile(mig.DownFile)
		if err != nil {
			return rolledBack, fmt.Errorf("read down migration %d: %w", mig.Version, err)
		}

		if beginner != nil {
			// (#794 R36) down migrations get the same atomicity as up: the
			// down SQL and the version-record DELETE land in one tx, so a
			// crash between them can no longer leave the schema rolled back
			// while the version row survives (replay would skip a migration
			// whose DDL is gone).
			if err := rollbackMigrationAtomic(ctx, beginner, mig, sql); err != nil {
				return rolledBack, err
			}
		} else {
			_, err = p.Exec(ctx, string(sql))
			if err != nil {
				return rolledBack, fmt.Errorf("execute down migration %d: %w", mig.Version, err)
			}
			_, err = p.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, mig.Version)
			if err != nil {
				return rolledBack, fmt.Errorf("remove migration record %d: %w", mig.Version, err)
			}
		}

		rolledBack++
		fmt.Printf("  ✓ migration %04d_%s rolled back\n", mig.Version, mig.Name)
	}

	return rolledBack, nil
}

// MigrateStatus returns the status of all migrations.
func MigrateStatus(ctx context.Context, p Pool, migrationsDir string) ([]MigrationStatus, error) {
	if err := EnsureMigrationsTable(ctx, p); err != nil {
		return nil, err
	}

	migrations, err := LoadMigrations(migrationsDir)
	if err != nil {
		return nil, err
	}

	// Get applied versions
	appliedMap := make(map[int]time.Time)
	rows, err := p.Query(ctx, `SELECT version, applied_at FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		var appliedAt time.Time
		if err := rows.Scan(&version, &appliedAt); err != nil {
			return nil, err
		}
		appliedMap[version] = appliedAt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var statuses []MigrationStatus
	for _, mig := range migrations {
		status := MigrationStatus{
			Version: mig.Version,
			Name:    mig.Name,
		}
		if appliedAt, ok := appliedMap[mig.Version]; ok {
			status.Applied = true
			status.AppliedAt = appliedAt
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

// applyMigrationAtomic applies one migration's SQL and records its version
// in a single transaction (#794 R35): either both land or neither does.
func applyMigrationAtomic(ctx context.Context, b Beginner, mig Migration, sql []byte) error {
	tx, err := b.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx for migration %d: %w", mig.Version, err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit

	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		return fmt.Errorf("execute migration %d (%s): %w", mig.Version, mig.Name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, mig.Version); err != nil {
		return fmt.Errorf("record migration %d: %w", mig.Version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %d: %w", mig.Version, err)
	}
	return nil
}

// migrationLockID is the fixed advisory-lock key for the schema_migrations
// domain (#794).
const migrationLockID = 8874001

// acquireMigrationLock (#794 R36) takes pg_advisory_xact_lock on PG inside a
// dedicated HELD-OPEN transaction and returns a release func. Holding the tx
// pins both the lock and its release to one pooled connection: closing the
// tx (release func) releases the lock automatically - no unlock call that
// could land on a different connection. Non-PG drivers return a no-op.
func acquireMigrationLock(ctx context.Context, p Pool) (func(), error) {
	if p.Driver() != DriverPostgres {
		return func() {}, nil
	}
	b, ok := p.(Beginner)
	if !ok {
		// No transaction support: no lock (legacy pools keep prior behavior).
		return func() {}, nil
	}
	// Lock-only tx: pg_advisory_xact_lock is released when this tx ends,
	// whichever way. It never touches data, so it can stay open while the
	// per-migration txs run on other connections.
	lockTx, err := b.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin migration lock tx: %w", err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockID); err != nil {
		_ = lockTx.Rollback(ctx)
		return nil, fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	return func() { _ = lockTx.Rollback(ctx) }, nil
}

// rollbackMigrationAtomic (#794 R36) applies one down migration and deletes
// its version record in a single transaction.
func rollbackMigrationAtomic(ctx context.Context, b Beginner, mig Migration, sql []byte) error {
	tx, err := b.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx for down migration %d: %w", mig.Version, err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit

	if _, err := tx.Exec(ctx, string(sql)); err != nil {
		return fmt.Errorf("execute down migration %d (%s): %w", mig.Version, mig.Name, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, mig.Version); err != nil {
		return fmt.Errorf("remove migration record %d: %w", mig.Version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit down migration %d: %w", mig.Version, err)
	}
	return nil
}
