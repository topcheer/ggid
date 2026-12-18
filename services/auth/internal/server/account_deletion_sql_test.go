package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The statements of handleAccountDeletion are plain SQL against the pool, so
// nothing compiles when a column is renamed or never existed. Two of them
// named columns that do not exist and failed on every account deletion,
// behind a logged error only:
//
//	UPDATE oidc_refresh_tokens SET revoked_at = NOW() ...   -- the column is `revoked`
//	DELETE FROM password_history WHERE ... tenant_id ...    -- the table has no tenant
//
// These tests read the schema from where the repository defines it and check
// every column the statements name.

// schemaRoots lists where tables are created, relative to this package:
// the deployed migrations, the per-service up migrations, and the tables the
// auth service creates when it starts (services/auth/internal/service).
var schemaRoots = []string{
	filepath.Join("..", "..", "..", "..", "deploy", "migrations", "*.sql"),
	filepath.Join("..", "..", "..", "..", "services", "*", "migrations", "*.up.sql"),
	filepath.Join("..", "service", "*.go"),
}

var (
	reCreateTable = regexp.MustCompile("(?i)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?(?:[A-Za-z_][A-Za-z0-9_]*\\.)?\"?([A-Za-z_][A-Za-z0-9_]*)\"?\\s*\\(")
	reAlterAdd    = regexp.MustCompile("(?i)ALTER\\s+TABLE\\s+(?:IF\\s+EXISTS\\s+)?(?:ONLY\\s+)?(?:[A-Za-z_][A-Za-z0-9_]*\\.)?\"?([A-Za-z_][A-Za-z0-9_]*)\"?\\s+ADD\\s+(?:COLUMN\\s+)?(?:IF\\s+NOT\\s+EXISTS\\s+)?\"?([A-Za-z_][A-Za-z0-9_]*)\"?\\s")
	reAlterDrop   = regexp.MustCompile("(?i)ALTER\\s+TABLE\\s+(?:IF\\s+EXISTS\\s+)?(?:ONLY\\s+)?(?:[A-Za-z_][A-Za-z0-9_]*\\.)?\"?([A-Za-z_][A-Za-z0-9_]*)\"?\\s+DROP\\s+COLUMN\\s+(?:IF\\s+EXISTS\\s+)?\"?([A-Za-z_][A-Za-z0-9_]*)\"?\\s")
	reSubquery    = regexp.MustCompile("(?is)\\(\\s*SELECT\\b.*?\\bFROM\\s+([A-Za-z_][A-Za-z0-9_]*)[^()]*\\)")
	reOuterTable  = regexp.MustCompile("(?is)^\\s*(?:UPDATE\\s+([A-Za-z_][A-Za-z0-9_]*)\\s+SET|DELETE\\s+FROM\\s+([A-Za-z_][A-Za-z0-9_]*))")
	reIdentifier  = regexp.MustCompile("[A-Za-z_][A-Za-z0-9_]*")
)

// tableConstraints open a line of a CREATE TABLE body that is not a column.
var tableConstraints = []string{"PRIMARY", "FOREIGN", "UNIQUE", "CHECK", "CONSTRAINT", "EXCLUDE", "LIKE"}

// sqlWords are never column names in the statements checked here.
var sqlWords = []string{
	"update", "set", "delete", "from", "where", "and", "or", "not", "is", "null", "in",
	"exists", "select", "insert", "into", "values", "true", "false", "default",
	"case", "when", "then", "else", "end", "as", "on", "join", "left", "right",
	"inner", "order", "group", "by", "limit", "returning", "between", "like", "ilike",
}

// schema counts, per table, how many CREATE TABLE definitions the repository
// holds and how many of them declare each column. A table is created by more
// than one definition in places (CREATE TABLE IF NOT EXISTS, so whichever
// runs first wins), and a column that only some of them declare is exactly
// what makes a statement work on one deployment and fail on another.
type schema struct {
	definitions map[string]int
	declared    map[string]map[string]int
	added       map[string]map[string]bool
	dropped     map[string]map[string]bool
}

func readSchema(t *testing.T) schema {
	t.Helper()
	s := schema{definitions: map[string]int{}, declared: map[string]map[string]int{}, added: map[string]map[string]bool{}, dropped: map[string]map[string]bool{}}
	for _, root := range schemaRoots {
		files, err := filepath.Glob(root)
		if err != nil {
			t.Fatalf("glob %s: %v", root, err)
		}
		if len(files) == 0 {
			t.Fatalf("%s matched no file: the schema would be empty and every check vacuous", root)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			text := stripSQLComments(string(raw))

			for _, m := range reCreateTable.FindAllStringSubmatchIndex(text, -1) {
				table := strings.ToLower(text[m[2]:m[3]])
				s.definitions[table]++
				body, ok := parenthesizedBody(text, m[1]-1)
				if !ok {
					continue
				}
				for _, column := range bodyColumns(body) {
					if s.declared[table] == nil {
						s.declared[table] = map[string]int{}
					}
					s.declared[table][column]++
				}
			}
			for _, m := range reAlterAdd.FindAllStringSubmatch(text, -1) {
				table, column := strings.ToLower(m[1]), strings.ToLower(m[2])
				if s.added[table] == nil {
					s.added[table] = map[string]bool{}
				}
				s.added[table][column] = true
			}
			for _, m := range reAlterDrop.FindAllStringSubmatch(text, -1) {
				table, column := strings.ToLower(m[1]), strings.ToLower(m[2])
				if s.dropped[table] == nil {
					s.dropped[table] = map[string]bool{}
				}
				s.dropped[table][column] = true
			}
		}
	}
	return s
}

// columnProblem explains why table.column is not safely part of the schema,
// or returns "" when it is.
func (s schema) columnProblem(table, column string) string {
	defs := s.definitions[table]
	if defs == 0 {
		return fmt.Sprintf("%s (not created anywhere in %s)", table, strings.Join(schemaRoots, ", "))
	}
	if s.dropped[table][column] {
		return fmt.Sprintf("%s.%s is dropped by a migration", table, column)
	}
	if s.added[table][column] {
		return ""
	}
	have := s.declared[table][column]
	switch {
	case have == defs:
		return ""
	case have == 0:
		return fmt.Sprintf("%s.%s is in no definition of %s", table, column, table)
	default:
		return fmt.Sprintf("%s.%s is declared by %d of the %d definitions of %s", table, column, have, defs, table)
	}
}

// parenthesizedBody returns the text between the parenthesis at open and its
// partner, ignoring parentheses inside string literals.
func parenthesizedBody(text string, open int) (string, bool) {
	if open < 0 || open >= len(text) || text[open] != '(' {
		return "", false
	}
	depth, quote := 0, byte(0)
	for i := open; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return text[open+1 : i], true
			}
		}
	}
	return "", false
}

// bodyColumns splits a CREATE TABLE body into its top-level definitions and
// returns the name of each one that is a column.
func bodyColumns(body string) []string {
	var columns []string
	depth, quote, start := 0, byte(0), 0
	segment := func(end int) {
		def := strings.TrimLeft(strings.TrimSpace(body[start:end]), "\t\n ")
		name := reIdentifier.FindString(def)
		if name == "" || slices.Contains(tableConstraints, strings.ToUpper(name)) {
			return
		}
		columns = append(columns, strings.ToLower(name))
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			segment(i)
			start = i + 1
		}
	}
	segment(len(body))
	return columns
}

func stripSQLComments(text string) string {
	text = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(text, " ")
	return regexp.MustCompile(`--[^\n]*`).ReplaceAllString(text, " ") // whole-line and trailing
}

// schemaProblems lists what a statement names that the schema does not
// safely have: "table.column" with the reason, or the table itself.
func schemaProblems(stmt string, s schema) []string {
	var problems []string
	text := regexp.MustCompile(`'[^\n']*'`).ReplaceAllString(stmt, "''")

	// A parenthesized subquery names columns of its own FROM table.
	for _, m := range reSubquery.FindAllStringSubmatchIndex(text, -1) {
		problems = append(problems, missingColumns(text[m[0]:m[1]], strings.ToLower(text[m[2]:m[3]]), s)...)
		text = text[:m[0]] + " (1) " + text[m[1]:]
	}
	m := reOuterTable.FindStringSubmatch(text)
	if m == nil {
		return append(problems, "<no UPDATE ... SET or DELETE FROM table>")
	}
	table := m[1]
	if table == "" {
		table = m[2]
	}
	return append(problems, missingColumns(text, strings.ToLower(table), s)...)
}

func missingColumns(text, table string, s schema) []string {
	if s.definitions[table] == 0 {
		return []string{s.columnProblem(table, "")}
	}
	clean := regexp.MustCompile(`::[A-Za-z_][A-Za-z0-9_]*`).ReplaceAllString(text, " ")
	clean = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*\s*\(`).ReplaceAllString(clean, " (") // function calls
	var missing []string
	for _, token := range reIdentifier.FindAllString(clean, -1) {
		token = strings.ToLower(token)
		if token == table || slices.Contains(sqlWords, token) {
			continue
		}
		if reason := s.columnProblem(table, token); reason != "" && !slices.Contains(missing, reason) {
			missing = append(missing, reason)
		}
	}
	return missing
}

func TestAccountDeletionStatementsNameExistingColumns(t *testing.T) {
	s := readSchema(t)
	value := reflect.ValueOf(accountDeletionSQL)
	typ := value.Type()
	if typ.NumField() != 13 {
		t.Fatalf("accountDeletionSQL has %d statements, the test documents 13", typ.NumField())
	}
	for i := 0; i < typ.NumField(); i++ {
		name, stmt := typ.Field(i).Name, value.Field(i).String()
		if !strings.Contains(stmt, "$1") {
			t.Errorf("%s does not bind the user id", name)
		}
		for _, problem := range schemaProblems(stmt, s) {
			t.Errorf("%s: %s\n  statement: %s", name, problem, stmt)
		}
	}
}

// The checker must see exactly the two defects production logged (SQLSTATE
// 42703 on every account deletion), otherwise the test above is vacuous.
func TestSchemaCheckRejectsTheStatementsThatFailedInProduction(t *testing.T) {
	s := readSchema(t)
	for stmt, want := range map[string]string{
		"UPDATE oidc_refresh_tokens SET revoked_at = NOW() WHERE user_id::text = $1 AND tenant_id::text = $2 AND revoked_at IS NULL": "oidc_refresh_tokens.revoked_at is in no definition of oidc_refresh_tokens",
		"DELETE FROM password_history WHERE user_id::text = $1 AND tenant_id::text = $2":                                             "password_history.tenant_id is declared by 1 of the 2 definitions of password_history",
		"UPDATE users SET no_such_column = NOW() WHERE id::text = $1":                                                                "users.no_such_column is in no definition of users",
		"DELETE FROM no_such_table WHERE user_id::text = $1":                                                                         "no_such_table (not created anywhere",
	} {
		if problems := schemaProblems(stmt, s); !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("the checker must report %q for\n  %s\n  got %v", want, stmt, problems)
		}
	}
	for _, stmt := range []string{
		"UPDATE users SET status = 'deleted' WHERE id::text = $1",
		"UPDATE refresh_tokens SET revoked_at = NOW() WHERE user_id::text = $1",
		"DELETE FROM backup_codes WHERE user_id = $1 AND tenant_id = $2",
		"DELETE FROM webauthn_credentials WHERE user_id = $1 AND tenant_id = $2",
	} {
		if problems := schemaProblems(stmt, s); len(problems) != 0 {
			t.Errorf("valid statement reported: %s -> %v", stmt, problems)
		}
	}
}

// Plain SQL does not check the argument count either. r261 shipped
// purgePasswordHistory with one placeholder and two arguments, and production
// logged "mismatched param and argument count" on every deletion. This test
// reads the calls: the arguments that follow each statement must be as many
// as the statement's placeholders, and those must be $1..$n.

var rePlaceholder = regexp.MustCompile(`\$(\d+)`)

// bindProblem says why stmt cannot be run with argc arguments, or "".
func bindProblem(stmt string, argc int) string {
	seen := map[int]bool{}
	for _, m := range rePlaceholder.FindAllStringSubmatch(stmt, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n == 0 {
			return fmt.Sprintf("%s is not a positive placeholder index", m[0])
		}
		seen[n] = true
	}
	for i := 1; i <= len(seen); i++ {
		if !seen[i] {
			return fmt.Sprintf("the placeholders are not $1..$%d: %v", len(seen), slices.Sorted(maps.Keys(seen)))
		}
	}
	if argc != len(seen) {
		return fmt.Sprintf("the statement takes %d argument(s), the call passes %d", len(seen), argc)
	}
	return ""
}

// statementCalls counts, per statement of accountDeletionSQL, the arguments
// that follow it in its h.pool.Exec(ctx, accountDeletionSQL.<name>, ...) call.
func statementCalls(t *testing.T) map[string]int {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		sel, ok := call.Args[1].(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "accountDeletionSQL" {
			calls[sel.Sel.Name] = len(call.Args) - 2
		}
		return true
	})
	return calls
}

func TestAccountDeletionStatementsBindTheArgumentsTheyAreCalledWith(t *testing.T) {
	calls := statementCalls(t)
	value := reflect.ValueOf(accountDeletionSQL)
	typ := value.Type()
	if len(calls) != typ.NumField() {
		t.Fatalf("http.go calls %d of the %d statements of accountDeletionSQL", len(calls), typ.NumField())
	}
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if problem := bindProblem(value.Field(i).String(), calls[name]); problem != "" {
			t.Errorf("%s: %s\n  statement: %s", name, problem, value.Field(i).String())
		}
	}
}

// The checker must see the mismatch that shipped in r261, and accept the
// statements as they are called now.
func TestBindProblemSeesTheR261Mismatch(t *testing.T) {
	for _, c := range []struct {
		stmt  string
		argc  int
		wants string
	}{
		{"DELETE FROM password_history WHERE user_id::text = $1", 2, "takes 1 argument(s), the call passes 2"},
		{"DELETE FROM password_history WHERE user_id::text = $1", 1, ""},
		{"UPDATE users SET deleted_at = NOW() WHERE id::text = $1 AND tenant_id::text = $2", 2, ""},
		{"UPDATE users SET deleted_at = NOW() WHERE id::text = $1 AND tenant_id::text = $2", 1, "takes 2 argument(s), the call passes 1"},
		{"DELETE FROM t WHERE a = $1 AND b = $3", 2, "not $1..$2"},
		{"UPDATE t SET a = $0", 1, "not a positive placeholder"},
	} {
		if got := bindProblem(c.stmt, c.argc); !strings.Contains(got, c.wants) || (c.wants == "" && got != "") {
			t.Errorf("bindProblem(%q, %d) = %q, want it to contain %q", c.stmt, c.argc, got, c.wants)
		}
	}
}
