package db

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// validIdentifier matches safe SQL identifiers (table/column names).
var validIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// isValidIdentifier returns true if the name is a safe SQL identifier.
func isValidIdentifier(name string) bool {
	return validIdentifier.MatchString(name)
}

// BackupFormat specifies the output format for database exports.
type BackupFormat string

const (
	FormatJSON BackupFormat = "json"
	FormatSQL  BackupFormat = "sql"
)

// TableData represents exported data from a single table.
type TableData struct {
	Name    string                   `json:"name"`
	Columns []string                 `json:"columns"`
	Rows    []map[string]interface{} `json:"rows"`
	Count   int                      `json:"count"`
}

// DatabaseExport represents a full database export.
type DatabaseExport struct {
	Driver    string      `json:"driver"`
	Timestamp string      `json:"timestamp"`
	Tables    []TableData `json:"tables"`
}

// ExportDatabase exports all table data from the database.
// For JSON format, writes a structured JSON document.
// For SQL format, writes INSERT statements.
func ExportDatabase(ctx context.Context, p Pool, format BackupFormat, w io.Writer) error {
	tables, err := listTables(ctx, p)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}

	switch format {
	case FormatJSON:
		return exportJSON(ctx, p, tables, w)
	case FormatSQL:
		return exportSQL(ctx, p, tables, w)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

// BackupTable exports a single table's data.
func BackupTable(ctx context.Context, p Pool, tableName string) (*TableData, error) {
	if !isValidIdentifier(tableName) {
		return nil, fmt.Errorf("invalid table name: %s", tableName)
	}
	return queryTableData(ctx, p, tableName)
}

// RestoreTable imports data into a single table from a TableData structure.
// It truncates the table first, then inserts all rows.
func RestoreTable(ctx context.Context, p Pool, tableName string, data *TableData) error {
	if data == nil || len(data.Rows) == 0 {
		return nil
	}

	// SECURITY: validate table name to prevent SQL injection via malicious import files.
	if !isValidIdentifier(tableName) {
		return fmt.Errorf("invalid table name: %q", tableName)
	}

	// Truncate existing data
	_, err := p.Exec(ctx, fmt.Sprintf("DELETE FROM %s", tableName))
	if err != nil {
		return fmt.Errorf("truncate %s: %w", tableName, err)
	}

	// Insert rows
	for _, row := range data.Rows {
		cols := make([]string, 0, len(row))
		vals := make([]any, 0, len(row))
		for col, val := range row {
			// SECURITY: validate column names to prevent SQL injection.
			if !isValidIdentifier(col) {
				return fmt.Errorf("invalid column name: %q", col)
			}
			cols = append(cols, col)
			vals = append(vals, val)
		}
		placeholders := makePlaceholders(len(cols), p.Driver())
		query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
			tableName,
			strings.Join(cols, ", "),
			placeholders,
		)
		_, err := p.Exec(ctx, query, vals...)
		if err != nil {
			return fmt.Errorf("insert into %s: %w", tableName, err)
		}
	}
	return nil
}

// ImportDatabase restores a full database from a JSON export.
func ImportDatabase(ctx context.Context, p Pool, data *DatabaseExport) error {
	// (#832 R50) the table-by-table DELETE+INSERT ran with NO transaction:
	// an FK failure mid-restore (alphabetical order puts api_keys before
	// tenants) left a chimera database - earlier tables replaced, the
	// failing one truncated-and-half-inserted, the rest stale - discovered
	// at the worst possible moment (disaster recovery). MigrateUp got the
	// same treatment in #794 R35/R36; restore now follows. Pools without
	// the Beginner capability (test fakes) keep the legacy path.
	b, ok := p.(Beginner)
	if !ok {
		for _, td := range data.Tables {
			if err := RestoreTable(ctx, p, td.Name, &td); err != nil {
				return fmt.Errorf("restore table %s: %w", td.Name, err)
			}
		}
		return nil
	}
	tx, err := b.Begin(ctx)
	if err != nil {
		return fmt.Errorf("restore: begin: %w", err)
	}
	defer tx.Rollback(ctx) // no-op after Commit
	for _, td := range data.Tables {
		if err := restoreTableTx(ctx, tx, td.Name, &td); err != nil {
			return fmt.Errorf("restore table %s: %w", td.Name, err)
		}
	}
	return tx.Commit(ctx)
}

// restoreTableTx is RestoreTable on a Tx handle - identical semantics
// (DELETE then row INSERTs) but inside the caller's transaction.
func restoreTableTx(ctx context.Context, tx Tx, tableName string, data *TableData) error {
	if data == nil || len(data.Rows) == 0 {
		return nil
	}
	if !isValidIdentifier(tableName) {
		return fmt.Errorf("invalid table name: %q", tableName)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM %s", tableName)); err != nil {
		return fmt.Errorf("truncate %s: %w", tableName, err)
	}
	for _, row := range data.Rows {
		cols := make([]string, 0, len(row))
		vals := make([]any, 0, len(row))
		for col, val := range row {
			if !isValidIdentifier(col) {
				return fmt.Errorf("invalid column name: %q", col)
			}
			cols = append(cols, col)
			vals = append(vals, val)
		}
		placeholders := makePlaceholders(len(cols), txDriver(tx))
		query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
			tableName,
			strings.Join(cols, ", "),
			placeholders,
		)
		if _, err := tx.Exec(ctx, query, vals...); err != nil {
			return fmt.Errorf("insert into %s: %w", tableName, err)
		}
	}
	return nil
}

// txDriver reports the placeholder dialect for a Tx handle. Both pool
// implementations pair Begin() with the pool's driver, and the pgx Tx
// wrapper carries no independent driver - reuse the $N (postgres) dialect
// unless the handle exposes Driver().
type driverAware interface{ Driver() DBDriver }

func txDriver(tx Tx) DBDriver {
	if d, ok := tx.(driverAware); ok {
		return d.Driver()
	}
	return DriverPostgres
}

// listTables returns all user table names in the database.
func listTables(ctx context.Context, p Pool) ([]string, error) {
	var query string
	switch p.Driver() {
	case DriverPostgres:
		query = `SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`
	case DriverMySQL:
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() ORDER BY table_name`
	case DriverSQLite:
		query = `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	default:
		return nil, fmt.Errorf("unsupported driver: %s", p.Driver())
	}

	rows, err := p.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

// queryTableData fetches all rows from a table as a TableData structure.
func queryTableData(ctx context.Context, p Pool, tableName string) (*TableData, error) {
	rows, err := p.Query(ctx, fmt.Sprintf("SELECT * FROM %s", tableName))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	// Get column names (we'll read all as []byte and convert)
	// Since our Rows interface doesn't expose Columns(), we'll use a different approach:
	// query with LIMIT 0 to get column types, then full query for data
	// For simplicity, we use JSON building approach
	// SECURITY: identifier already validated by BackupTable caller.
	td := &TableData{Name: tableName}
	for rows.Next() {
		var rowData map[string]interface{}
		if err := rows.Scan(&rowData); err != nil {
			// (#587 R29) a dropped row means an incomplete BACKUP written
			// as success - fail the export instead of counting air.
			return nil, err
		}
		td.Rows = append(td.Rows, rowData)
		td.Count++
	}
	return td, rows.Err()
}

// exportJSON writes the full database export as JSON.
func exportJSON(ctx context.Context, p Pool, tables []string, w io.Writer) error {
	export := DatabaseExport{
		Driver:    string(p.Driver()),
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}

	for _, table := range tables {
		td, err := queryTableData(ctx, p, table)
		if err != nil {
			// (#587 R29) silently skipping a table wrote INCOMPLETE
			// backups as success - discovered only at restore time.
			return fmt.Errorf("export table %s: %w", table, err)
		}
		export.Tables = append(export.Tables, *td)
	}

	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(export)
}

// exportSQL writes INSERT statements for all tables.
func exportSQL(ctx context.Context, p Pool, tables []string, w io.Writer) error {
	fmt.Fprintf(w, "-- GGID Database Export\n")
	fmt.Fprintf(w, "-- Driver: %s\n", p.Driver())
	fmt.Fprintf(w, "-- Timestamp: %s\n\n", time.Now().UTC().Format(time.RFC3339))

	for _, table := range tables {
		td, err := queryTableData(ctx, p, table)
		if err != nil {
			// (#587 R29) errors fail the export; only genuinely empty
			// tables are skipped (previously conflated).
			return fmt.Errorf("export table %s: %w", table, err)
		}
		if td.Count == 0 {
			continue
		}
		fmt.Fprintf(w, "-- Table: %s (%d rows)\n", table, td.Count)
		for _, row := range td.Rows {
			cols := make([]string, 0, len(row))
			vals := make([]string, 0, len(row))
			for col, val := range row {
				cols = append(cols, col)
				vals = append(vals, formatSQLValue(val))
			}
			fmt.Fprintf(w, "INSERT INTO %s (%s) VALUES (%s);\n",
				table, strings.Join(cols, ", "), strings.Join(vals, ", "))
		}
		fmt.Fprintln(w)
	}
	return nil
}

// makePlaceholders generates $1, $2, ... (postgres) or ?, ?, ... (mysql/sqlite).
func makePlaceholders(n int, driver DBDriver) string {
	if driver == DriverPostgres {
		parts := make([]string, n)
		for i := 0; i < n; i++ {
			parts[i] = fmt.Sprintf("$%d", i+1)
		}
		return strings.Join(parts, ", ")
	}
	return strings.Repeat("?, ", n-1) + "?"
}

// formatSQLValue formats a Go value as an SQL literal.
func formatSQLValue(v interface{}) string {
	switch val := v.(type) {
	case nil:
		return "NULL"
	case string:
		return fmt.Sprintf("'%s'", strings.ReplaceAll(val, "'", "''"))
	case bool:
		if val {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", val)
	}
}
