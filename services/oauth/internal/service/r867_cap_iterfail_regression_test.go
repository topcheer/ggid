package service

// (#867 R67) regression: the CAP policy loop must fail CLOSED not only on
// unrecognized actions (#210 R82) but also when the iteration itself breaks -
// a swallowed scan error or an interrupted rows stream used to fall through
// to "no policies matched" = fail-open.

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type capErrRows struct {
	rows     [][]byte
	idx      int
	scanErr  error // fail the first Scan with this
	iterErr  error // returned by Err() after exhaustion
	scanDone bool
}

func (r *capErrRows) Close()                                       {}
func (r *capErrRows) Conn() *pgx.Conn                              { return nil }
func (r *capErrRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *capErrRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *capErrRows) Next() bool {
	r.idx++
	return r.idx <= len(r.rows)
}
func (r *capErrRows) Scan(dest ...any) error {
	if r.scanErr != nil && !r.scanDone {
		r.scanDone = true
		return r.scanErr
	}
	bp, ok := dest[0].(*[]byte)
	if !ok {
		return stderrors.New("bad dest type")
	}
	*bp = r.rows[r.idx-1]
	return nil
}
func (r *capErrRows) Err() error             { return r.iterErr }
func (r *capErrRows) Values() ([]any, error) { return nil, nil }
func (r *capErrRows) RawValues() [][]byte    { return nil }

type capErrPool struct{ r *capErrRows }

func (p *capErrPool) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}
func (p *capErrPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	if p.r == nil {
		return nil, stderrors.New("no policies")
	}
	return p.r, nil
}
func (p *capErrPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

func TestCAP_IterationFailureFailsClosed_R867(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	policy := []byte(`{"name":"p1","enabled":true,"actions":{"action":"allow"}}`)

	// Leg 1: a scan error mid-iteration must block, not skip the row.
	svc.SetPool(&capErrPool{r: &capErrRows{rows: [][]byte{policy}, scanErr: stderrors.New("scan broke")}})
	act, pol := svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
	if act != "block" || pol != "cap-db-error" {
		t.Fatalf("scan error must fail closed, got (%q,%q)", act, pol)
	}

	// Leg 2: rows.Err() after exhaustion must block, not "no policies matched".
	// A disabled policy skips every row so the loop runs to completion and
	// reaches the post-loop Err() check.
	svc.SetPool(&capErrPool{r: &capErrRows{rows: [][]byte{[]byte(`{"name":"p1","enabled":false,"actions":{"action":"deny"}}`)}, iterErr: stderrors.New("stream broke")}})
	act, pol = svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
	if act != "block" || pol != "cap-db-error" {
		t.Fatalf("iteration error must fail closed, got (%q,%q)", act, pol)
	}

	// Control: healthy rows still evaluate normally (this policy allows).
	// Reuse the disabled-row shape with no injected error: loop completes
	// cleanly and falls through to "no policies matched" = allow.
	svc.SetPool(&capErrPool{r: &capErrRows{rows: [][]byte{[]byte(`{"name":"p1","enabled":false,"actions":{"action":"deny"}}`)}}})
	act, _ = svc.evaluateConditionalAccess(context.Background(), uuid.New(), uuid.New(), "alice")
	if act != "allow" {
		t.Fatalf("healthy iteration must still allow, got %q", act)
	}
}
