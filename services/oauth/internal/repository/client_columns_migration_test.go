package repository

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// migrationDir is the directory the deploy job reads: it applies every *.sql
// file there, in file-name order, on every run.
const migrationDir = "../../../../deploy/migrations"

// migrationColumns returns the columns that the migration files create for
// table, mapped to the file that creates each one.
//
// A column counts when the table's CREATE TABLE body declares it or when an
// "ALTER TABLE <table> ADD COLUMN <name>" statement adds it. Tables and
// columns that a service creates for itself at runtime are out of scope, and
// so is anything a statement adds by other means.
func migrationColumns(t *testing.T, table string) map[string]string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(migrationDir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("reading %s: %v (found %d files)", migrationDir, err, len(files))
	}
	sort.Strings(files)

	create := regexp.MustCompile(`(?i)CREATE TABLE\s+(?:IF NOT EXISTS\s+)?` + table + `\s*\(`)
	add := regexp.MustCompile(`(?i)ALTER TABLE\s+(?:IF EXISTS\s+)?` + table +
		`\s+ADD\s+(?:COLUMN\s+)?(?:IF NOT EXISTS\s+)?([a-z_][a-z0-9_]*)`)
	// A column line: a lower-case identifier, then its type (an upper-case word).
	column := regexp.MustCompile(`(?m)^\s*([a-z_][a-z0-9_]*)\s+(?i:[A-Z])`)

	cols := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(b)

		if loc := create.FindStringIndex(sql); loc != nil {
			body := sql[loc[1]:]
			end := strings.Index(body, "\n)")
			if end < 0 {
				t.Fatalf("%s: CREATE TABLE %s has no closing line starting with \")\"", f, table)
			}
			for _, m := range column.FindAllStringSubmatch(body[:end], -1) {
				cols[m[1]] = filepath.Base(f)
			}
		}
		for _, m := range add.FindAllStringSubmatch(sql, -1) {
			cols[m[1]] = filepath.Base(f)
		}
	}
	if len(cols) == 0 {
		t.Fatalf("no migration in %s creates table %q", migrationDir, table)
	}
	return cols
}

// The client repository has no database in the default test run, so the
// columns it selects are checked against the migration files instead.
//
// auth_methods was once selected here but created by no migration (it had been
// added to the live database by hand). On a database built from the migrations
// every client lookup then failed with "column does not exist", which the
// service reports as "client not found", so no token could be issued at all.
func TestClientColumnsAreCreatedByMigrations(t *testing.T) {
	cols := migrationColumns(t, "oauth_clients")

	var missing []string
	for _, c := range strings.Split(clientColumns, ",") {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		if _, ok := cols[c]; !ok {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("oauth_clients columns that clientColumns selects but no file in %s creates: %s",
			migrationDir, strings.Join(missing, ", "))
	}
}
