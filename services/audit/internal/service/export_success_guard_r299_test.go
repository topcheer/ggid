package service

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/audit/internal/domain"
)

// (#514 R299) success-path guard for the remove-on-error branch: a
// successful export must leave exactly the one output file in outputDir
// (the new Close+os.Remove error branch must never fire on success).
// The error branch itself has no deterministic failure injection without
// a writer seam (see commit message) - this pins the invariant it guards.
func TestExportService_SuccessLeavesSingleFile_R299(t *testing.T) {
	dir := t.TempDir()
	svc := NewExportService(dir, 1000)
	events := []domain.AuditEvent{{ID: uuid.New(), Action: "login"}}
	filter := ExportFilter{TenantID: uuid.New()}
	for _, format := range []ExportFormat{ExportCSV, ExportJSON} {
		res, err := svc.ExportEvents(context.Background(), events, filter, format)
		if err != nil {
			t.Fatalf("format %v: export must succeed, got %v (#514 R299)", format, err)
		}
		if res == nil || res.FilePath == "" {
			t.Fatalf("format %v: missing result/file path (#514 R299)", format)
		}
		if _, err := os.Stat(res.FilePath); err != nil {
			t.Fatalf("format %v: output file must exist after success: %v (#514 R299)", format, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 { // csv + json
		t.Fatalf("output dir must hold exactly the 2 successful exports, found %d (#514 R299)", len(entries))
	}
}
