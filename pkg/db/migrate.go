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
		if p.Driver() == DriverPostgres {
			// pg_advisory_lock: session-level, released on disconnect/commit.
			// Fixed lock id derived from the schema_migrations domain.
			if _, err := p.Exec(ctx, `SELECT pg_advisory_lock(8874001)`); err != nil {
				return applied, fmt.Errorf("acquire migration advisory lock: %w", err)
			}
			defer func() {
				_, _ = p.Exec(ctx, `SELECT pg_advisory_unlock(8874001)`)
			}()
		}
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

		_, err = p.Exec(ctx, string(sql))
		if err != nil {
			return rolledBack, fmt.Errorf("execute down migration %d: %w", mig.Version, err)
		}

		_, err = p.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, mig.Version)
		if err != nil {
			return rolledBack, fmt.Errorf("remove migration record %d: %w", mig.Version, err)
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
