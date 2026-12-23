package repository

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Regression: GET /api/v1/users/search?q=... answered 500 in production.
// The search disjunction carried a single ESCAPE after the closing
// parenthesis of the OR-group, which PostgreSQL rejects with
// "syntax error at or near ESCAPE". Mocked tests cannot see it - only a real
// server parses the fragment.

func TestUserSearchPredicate_EscapeBoundToEachILIKE(t *testing.T) {
	p := userSearchPredicate(7)
	if strings.Contains(p, ") ESCAPE") {
		t.Fatalf("ESCAPE must not follow the OR-group: %s", p)
	}
	for _, col := range []string{"username", "email", "display_name", "phone"} {
		want := col + " ILIKE $7 ESCAPE '\\'"
		if !strings.Contains(p, want) {
			t.Errorf("predicate %q lacks %q", p, want)
		}
	}
	if strings.Count(p, "ESCAPE") != 4 || strings.Count(p, "ILIKE") != 4 {
		t.Errorf("expected 4 ILIKE each with its own ESCAPE: %s", p)
	}
	if !strings.HasPrefix(p, "(") || !strings.HasSuffix(p, ")") {
		t.Errorf("predicate must stay one parenthesised group: %s", p)
	}
}

// TestUserSearchPredicate_OldGroupEscapeIsRejected documents the failure mode
// the fix addresses and proves this file's method really detects it.
func TestUserSearchPredicate_OldGroupEscapeIsRejected(t *testing.T) {
	conn := openSearchTestConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	old := "(username ILIKE $1 OR email ILIKE $1 OR display_name ILIKE $1 OR phone ILIKE $1) ESCAPE '\\'"
	_, err := conn.Exec(ctx, "SELECT count(*) FROM (SELECT '' AS username, '' AS email, '' AS display_name, '' AS phone) u WHERE "+old, "%vc%")
	if err == nil {
		t.Fatal("the old group-level ESCAPE should be a syntax error on PostgreSQL")
	}
	if !strings.Contains(err.Error(), "ESCAPE") {
		t.Fatalf("expected the syntax error to point at ESCAPE, got: %v", err)
	}
}

// TestUserSearchPredicate_PostgresParses runs the real predicate and the real
// escaping against PostgreSQL when GGID_TEST_DATABASE_URL is set.
func TestUserSearchPredicate_PostgresParses(t *testing.T) {
	conn := openSearchTestConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Distinct domains: a case-insensitive substring of one address must not
	// accidentally match the others ("ali" is inside "example.invalid").
	const rows = `(VALUES ('alice', 'alice@example.com', 'Alice A', '+100'),` +
		` ('a%c', 'pct@example.net', NULL, NULL),` +
		` ('bob', 'bob@example.org', 'Bob B', '+200'))` +
		` AS u(username, email, display_name, phone)`
	search := func(pattern string) (count int) {
		t.Helper()
		var n int
		err := conn.QueryRow(ctx,
			"SELECT count(*) FROM "+rows+" WHERE "+userSearchPredicate(1),
			"%"+escapeLikeWildcards(pattern)+"%",
		).Scan(&n)
		if err != nil {
			t.Fatalf("predicate rejected by PostgreSQL: %v", err)
		}
		return n
	}

	if got := search("ali"); got != 1 {
		t.Errorf("substring match: want 1 (alice), got %d", got)
	}
	if got := search("@example"); got != 3 {
		t.Errorf("match on one of several columns: want 3, got %d", got)
	}
	if got := search("%"); got != 1 {
		t.Errorf("a literal %% in the input must match only the row holding a literal %%%%: want 1, got %d", got)
	}
	if got := search("a_ce"); got != 0 {
		t.Errorf("_ must be escaped (no single-char wildcard): want 0, got %d", got)
	}
	if got := search("zzz"); got != 0 {
		t.Errorf("no match: want 0, got %d", got)
	}
}

// openSearchTestConn returns a plain connection to the database named by
// GGID_TEST_DATABASE_URL, or skips the test (same gate as the idpconfig store
// tests). The statements here are read-only and need no schema.
func openSearchTestConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("GGID_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GGID_TEST_DATABASE_URL not set — skipping Postgres predicate test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("cannot connect (need a reachable database): %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
