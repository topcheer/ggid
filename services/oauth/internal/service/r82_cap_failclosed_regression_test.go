package service

// (#210 R82) regression: evaluateConditionalAccess must fail CLOSED when a
// matched policy carries an unrecognized action - the old contract silently
// downgraded to "allow", skipping require_mfa step-up and block/deny on the
// live password-grant path.

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// capRows serves one JSONB policy row per Next().
type capRows struct {
	rows [][]byte
	idx  int
}

func (r *capRows) Close()                                       {}
func (r *capRows) Conn() *pgx.Conn                              { return nil }
func (r *capRows) Err() error                                   { return nil }
func (r *capRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *capRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *capRows) Next() bool {
	r.idx++
	return r.idx <= len(r.rows)
}
func (r *capRows) Scan(dest ...any) error {
	if len(dest) != 1 {
		return stderrors.New("bad dest")
	}
	bp, ok := dest[0].(*[]byte)
	if !ok {
		return stderrors.New("bad dest type")
	}
	*bp = r.rows[r.idx-1]
	return nil
}
func (r *capRows) Values() ([]any, error) { return nil, nil }
func (r *capRows) RawValues() [][]byte    { return nil }

// capPool implements PoolQuerier serving the configured policy rows.
type capPool struct{ rows [][]byte }

func (p *capPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}
func (p *capPool) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if len(p.rows) == 0 {
		return nil, stderrors.New("no policies")
	}
	return &capRows{rows: p.rows}, nil
}
func (p *capPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

func TestCAP_UnrecognizedActionFailsClosed(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()

	// Stored legacy garbage: action "Block" (typo) on an enabled, matching policy.
	svc.SetPool(&capPool{rows: [][]byte{[]byte(
		`{"name":"p1","enabled":true,"actions":{"action":"Block"}}`)}})
	act, policy := svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
	if act != "block" || policy != "p1" {
		t.Fatalf("#210: got (%q,%q), want (\"block\",\"p1\") - matched policy with unrecognized action must fail closed", act, policy)
	}

	// Explicit allow still allows.
	svc.SetPool(&capPool{rows: [][]byte{[]byte(
		`{"name":"p2","enabled":true,"actions":{"action":"allow"}}`)}})
	act, _ = svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
	if act != "allow" {
		t.Fatalf("#210: explicit allow must still allow, got %q", act)
	}

	// Recognized enforcement actions pass through.
	for _, a := range []string{"deny", "require_mfa"} {
		svc.SetPool(&capPool{rows: [][]byte{[]byte(
			`{"name":"p3","enabled":true,"actions":{"action":"` + a + `"}}`)}})
		act, _ = svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
		if act != a {
			t.Fatalf("#210: recognized action %q must pass through, got %q", a, act)
		}
	}
}
