package repository

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#HIGH-1 pentest 2026-12-01) OwnedTable.HasTenantID is a claim about the
// schema. The claim was wrong for four tables (user_roles, password_history,
// email_verification_tokens, user_emails have no tenant_id column), which
// turned every DeleteUser / GDPR self-delete / tenant wipe into SQLSTATE
// 42703 and a 500. This guard parses the migration DDL the deployed database
// is built from and fails the build when a UserOwnedTables entry references a
// column the schema does not have.
//
// Sources: deploy/migrations/*.sql (the canonical roll-up applied to the
// shared database) plus the backup_codes DDL the auth service executes at
// boot (services/auth/internal/service/backup_codes_pg.go). There is no
// Postgres testcontainer harness in this repo, so this is the cheapest
// schema-coupled check; the live cascade is verified on the deployment.

func ddlSources(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..")
	paths, err := filepath.Glob(filepath.Join(root, "deploy", "migrations", "*.sql"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no migration files under %s: %v", filepath.Join(root, "deploy", "migrations"), err)
	}
	sort.Strings(paths)
	paths = append(paths, filepath.Join(root, "services", "auth", "internal", "service", "backup_codes_pg.go"))
	srcs := make([]string, 0, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read DDL source %s: %v", p, err)
		}
		srcs = append(srcs, string(b))
	}
	return srcs
}

var sqlIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// subSelectRe matches `IN (SELECT <col> FROM <table> WHERE <col>` in a wipe
// statement: group 1 = base table, group 2 = the column it filters on.
var subSelectRe = regexp.MustCompile(`(?i)\(\s*SELECT\s+[A-Za-z_][A-Za-z0-9_]*\s+FROM\s+([A-Za-z_][A-Za-z0-9_]*)\s+WHERE\s+([A-Za-z_][A-Za-z0-9_]*)`)

// stripSQLComments removes `-- ...` line comments (they can carry unbalanced
// parentheses or column-like words).
func stripSQLComments(src string) string {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if idx := strings.Index(l, "--"); idx >= 0 {
			lines[i] = l[:idx]
		}
	}
	return strings.Join(lines, "\n")
}

// tableColumns returns the columns `table` has after applying src (in file
// order): CREATE TABLE bodies, ALTER TABLE ... ADD COLUMN and DROP COLUMN.
// The returned bool reports whether the table is created at all.
func tableColumns(srcs []string, table string) (map[string]bool, bool) {
	cols := map[string]bool{}
	found := false
	quoted := regexp.QuoteMeta(table)
	createRe := regexp.MustCompile(`(?i)CREATE TABLE (?:IF NOT EXISTS )?(?:public\.)?` + quoted + `\s*\(`)
	addRe := regexp.MustCompile(`(?i)ALTER TABLE (?:ONLY )?(?:IF EXISTS )?(?:public\.)?` + quoted + `\s+ADD COLUMN (?:IF NOT EXISTS )?([A-Za-z_][A-Za-z0-9_]*)`)
	dropRe := regexp.MustCompile(`(?i)ALTER TABLE (?:ONLY )?(?:IF EXISTS )?(?:public\.)?` + quoted + `\s+DROP COLUMN (?:IF EXISTS )?([A-Za-z_][A-Za-z0-9_]*)`)

	for _, raw := range srcs {
		src := stripSQLComments(raw)
		for _, m := range createRe.FindAllStringIndex(src, -1) {
			found = true
			// m[1] is just past the opening '(' - start there so depth accounting
			// begins at 1 and nested calls like gen_random_uuid() do not close it.
			for _, item := range splitTopLevel(parenBody(src[m[1]-1:])) {
				name := sqlIdentRe.FindString(strings.TrimSpace(item))
				switch strings.ToUpper(name) {
				case "", "PRIMARY", "UNIQUE", "FOREIGN", "CONSTRAINT", "CHECK", "EXCLUDE", "LIKE":
					continue
				}
				cols[strings.ToLower(name)] = true
			}
		}
		for _, m := range addRe.FindAllStringSubmatch(src, -1) {
			cols[strings.ToLower(m[1])] = true
		}
		for _, m := range dropRe.FindAllStringSubmatch(src, -1) {
			delete(cols, strings.ToLower(m[1]))
		}
	}
	return cols, found
}

// splitTopLevel splits a CREATE TABLE body on commas that are not inside
// parentheses or single quotes, so `id TEXT PRIMARY KEY, tenant_id UUID,` on
// one line yields two column definitions (026_policy_memory_maps.sql style).
func splitTopLevel(s string) []string {
	out := []string{}
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			for i+1 < len(s) && s[i+1] != '\'' {
				i++
			}
			i++
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// parenBody returns the text between the opening '(' at s[0] and its match.
func parenBody(s string) string {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			for i+1 < len(s) && s[i+1] != '\'' {
				i++
			}
			i++
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[1:i]
			}
		}
	}
	return s[1:]
}

func TestUserOwnedTables_SchemaGuard(t *testing.T) {
	srcs := ddlSources(t)
	for _, tbl := range UserOwnedTables {
		t.Run(tbl.Name, func(t *testing.T) {
			cols, found := tableColumns(srcs, tbl.Name)
			if !found {
				t.Fatalf("UserOwnedTables entry %q has no CREATE TABLE in deploy/migrations (or backup_codes DDL): a DELETE against it would 42703 and abort the whole cascade", tbl.Name)
			}
			if !cols["user_id"] {
				t.Fatalf("%s: schema has no user_id column but the predicate is `WHERE user_id = $1` (columns: %v)", tbl.Name, keys(cols))
			}
			if has := cols["tenant_id"]; has != tbl.HasTenantID {
				t.Fatalf("%s: HasTenantID=%v but schema tenant_id present=%v - update the OwnedTable entry (columns: %v)", tbl.Name, tbl.HasTenantID, has, keys(cols))
			}
		})
	}
}

// TestTenantWipeTables_SchemaGuard covers the tenant-wipe tail with the same
// DDL check as TestUserOwnedTables_SchemaGuard. The first column named after
// WHERE is the one the predicate filters on; a statement whose column the
// schema lacks is exactly the 42703 that broke every DELETE /tenants/{id}
// (user_external_identities has no tenant_id).
func TestTenantWipeTables_SchemaGuard(t *testing.T) {
	srcs := ddlSources(t)
	whereCol := regexp.MustCompile(`(?i)\bWHERE\s+([A-Za-z_][A-Za-z0-9_]*)`)
	seen := map[string]bool{}
	for _, wt := range TenantWipeTables {
		t.Run(wt.Name, func(t *testing.T) {
			if seen[wt.Name] {
				t.Fatalf("TenantWipeTables lists %q twice", wt.Name)
			}
			seen[wt.Name] = true
			cols, found := tableColumns(srcs, wt.Name)
			if !found {
				t.Fatalf("TenantWipeTables entry %q has no CREATE TABLE in deploy/migrations: the wipe would 42703 and abort", wt.Name)
			}
			if !strings.HasPrefix(wt.SQL, "DELETE FROM "+wt.Name+" WHERE ") {
				t.Fatalf("%s: SQL %q must be `DELETE FROM <name> WHERE ...` so Name and the statement cannot drift apart", wt.Name, wt.SQL)
			}
			m := whereCol.FindStringSubmatch(wt.SQL)
			if m == nil {
				t.Fatalf("%s: no `WHERE <column>` in %q", wt.Name, wt.SQL)
			}
			if !cols[strings.ToLower(m[1])] {
				t.Fatalf("%s: predicate filters on %s but the schema has no such column (columns: %v)", wt.Name, m[1], keys(cols))
			}
			// `IN (SELECT id FROM <base> WHERE <col> ...)`: the subselect's own
			// table and column must exist too (user_external_identities resolves
			// through users.tenant_id, role_permissions through roles.tenant_id).
			for _, sub := range subSelectRe.FindAllStringSubmatch(wt.SQL, -1) {
				bcols, bfound := tableColumns(srcs, sub[1])
				if !bfound {
					t.Fatalf("%s: subselect FROM %s but no CREATE TABLE for it in the DDL sources", wt.Name, sub[1])
				}
				if !bcols[strings.ToLower(sub[2])] {
					t.Fatalf("%s: subselect filters %s on %s but that table has no such column (columns: %v)", wt.Name, sub[1], sub[2], keys(bcols))
				}
			}
		})
	}
	// `users` and `roles` must come after every entry that selects through them.
	pos := map[string]int{}
	for i, wt := range TenantWipeTables {
		pos[wt.Name] = i
	}
	for _, dep := range []struct{ dependent, base string }{
		{"user_external_identities", "users"},
		{"role_permissions", "roles"},
	} {
		if pos[dep.dependent] > pos[dep.base] {
			t.Errorf("TenantWipeTables order: %s (idx %d) must run before %s (idx %d) is deleted", dep.dependent, pos[dep.dependent], dep.base, pos[dep.base])
		}
	}
	// Every user-owned table is wiped ahead of the tail, so the whole prefix is
	// ahead of `users` - nothing in the tail may be user-scoped-only.
	for _, ot := range UserOwnedTables {
		if seen[ot.Name] {
			t.Errorf("%s is in both UserOwnedTables and TenantWipeTables", ot.Name)
		}
	}
}

// TestOwnedTable_PredicateShapes pins the two statement shapes and the four
// known user-scoped tables, independent of the DDL parser.
func TestOwnedTable_PredicateShapes(t *testing.T) {
	for _, tbl := range UserOwnedTables {
		if tbl.HasTenantID {
			if got, want := tbl.DeleteByUserSQL(), "DELETE FROM "+tbl.Name+" WHERE user_id = $1 AND tenant_id = $2"; got != want {
				t.Errorf("DeleteByUserSQL = %q, want %q", got, want)
			}
			if got, want := tbl.DeleteByTenantSQL(), "DELETE FROM "+tbl.Name+" WHERE tenant_id = $1::uuid"; got != want {
				t.Errorf("DeleteByTenantSQL = %q, want %q", got, want)
			}
			if n := len(tbl.UserArgs(uuid.Nil, uuid.Nil)); n != 2 {
				t.Errorf("%s: UserArgs len = %d, want 2", tbl.Name, n)
			}
			continue
		}
		if got, want := tbl.DeleteByUserSQL(), "DELETE FROM "+tbl.Name+" WHERE user_id = $1"; got != want {
			t.Errorf("DeleteByUserSQL = %q, want %q", got, want)
		}
		want := "DELETE FROM " + tbl.Name + " WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1::uuid)"
		if got := tbl.DeleteByTenantSQL(); got != want {
			t.Errorf("DeleteByTenantSQL = %q, want %q", got, want)
		}
		if n := len(tbl.UserArgs(uuid.Nil, uuid.Nil)); n != 1 {
			t.Errorf("%s: UserArgs len = %d, want 1", tbl.Name, n)
		}
	}
	for _, name := range []string{"user_roles", "password_history", "email_verification_tokens", "user_emails"} {
		ot, ok := ownedTableByName(name)
		if !ok {
			t.Errorf("%s missing from UserOwnedTables", name)
			continue
		}
		if ot.HasTenantID {
			t.Errorf("%s has no tenant_id column: must be HasTenantID=false (#HIGH-1 42703)", name)
		}
	}
	if got, want := len(UserOwnedTableNames()), len(UserOwnedTables); got != want {
		t.Errorf("UserOwnedTableNames len = %d, want %d", got, want)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "..", "..", "deploy", "migrations", "001_all_up.sql")); err != nil {
		t.Fatalf("migration root moved: %v", err)
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
