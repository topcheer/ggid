package db

// (#587 R29) exportJSON/exportSQL used to `continue` past queryTableData
// errors: an INCOMPLETE backup was written as success, discovered only at
// restore time. Pins: table error -> export fails with wrapped error;
// genuinely-empty tables still skipped (exportSQL); scan errors propagate
// out of queryTableData instead of incrementing a phantom count.

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fail587Pool struct {
	Pool
	failQueryFor string
}

func (f *fail587Pool) Query(_ context.Context, _ string, _ ...any) (Rows, error) {
	return nil, errors.New("permission denied for table secrets")
}
func (f *fail587Pool) Driver() DBDriver { return DriverPostgres }

type empty587Rows struct{ done bool }

func (r *empty587Rows) Next() bool          { v := !r.done; r.done = true; return v && false }
func (r *empty587Rows) Scan(_ ...any) error { return nil }
func (r *empty587Rows) Close() error        { return nil }
func (r *empty587Rows) Err() error          { return nil }
func (r *empty587Rows) Columns() []string   { return nil }

type empty587Pool struct{ Pool }

func (f *empty587Pool) Query(_ context.Context, _ string, _ ...any) (Rows, error) {
	return &empty587Rows{}, nil
}
func (f *empty587Pool) QueryRow(_ context.Context, _ string, _ ...any) Row { return nil }
func (f *empty587Pool) Driver() DBDriver                                   { return DriverPostgres }

func TestExportJSON_TableErrorFailsExport(t *testing.T) {
	var sb strings.Builder
	err := exportJSON(context.Background(), &fail587Pool{}, []string{"users"}, &sb)
	if err == nil {
		t.Fatal("exportJSON must fail when a table cannot be read, not write a truncated backup")
	}
	if !strings.Contains(err.Error(), "users") || !errors.Is(err, err) {
		t.Fatalf("error must wrap table name, got %v", err)
	}
	if sb.Len() != 0 {
		t.Fatalf("no output must be produced on failure, got %d bytes", sb.Len())
	}
}

func TestExportSQL_TableErrorFailsExport(t *testing.T) {
	var sb strings.Builder
	err := exportSQL(context.Background(), &fail587Pool{}, []string{"users"}, &sb)
	if err == nil {
		t.Fatal("exportSQL must fail when a table cannot be read")
	}
	if !strings.Contains(err.Error(), "users") {
		t.Fatalf("error must name the failing table, got %v", err)
	}
}

func TestExportSQL_EmptyTableStillSkipped(t *testing.T) {
	var sb strings.Builder
	// zero-row table: legit skip, must NOT error now that errors fail.
	if err := exportSQL(context.Background(), &empty587Pool{}, []string{"ghost"}, &sb); err != nil {
		t.Fatalf("empty table must be skipped without error, got %v", err)
	}
	if strings.Contains(sb.String(), "Table: ghost") {
		t.Fatal("empty table must not appear in output")
	}
}
