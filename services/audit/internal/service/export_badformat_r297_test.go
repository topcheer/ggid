package service

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/audit/internal/domain"
)

// (#512 R297) an unsupported export format containing path separators must
// be rejected BEFORE any file is created: ExportEvents used to build the
// filename (format interpolated) and os.OpenFile(O_CREATE) BEFORE the
// format whitelist switch, so a format like "x/../../pwn" escaped outputDir
// via filepath.Join and wrote an empty file outside it before the default
// branch rejected the format. Discriminator: error returned AND the output
// directory stays empty.
func TestExportService_BadFormatCreatesNoFile_R297(t *testing.T) {
	dir := t.TempDir()
	svc := NewExportService(dir, 1000)

	events := []domain.AuditEvent{{ID: uuid.New(), Action: "login"}}
	for _, format := range []ExportFormat{
		ExportFormat("x/../../pwn"),
		ExportFormat("../escape"),
		ExportFormat("xlsx"),
	} {
		_, err := svc.ExportEvents(context.Background(), events, ExportFilter{}, format)
		if err == nil {
			t.Fatalf("format %q: expected unsupported-format error, got nil (#512 R297)", format)
		}
		entries, rdErr := os.ReadDir(dir)
		if rdErr != nil {
			t.Fatalf("read output dir: %v", rdErr)
		}
		if len(entries) != 0 {
			t.Fatalf("format %q: output dir must stay empty, found %d entries (file created before whitelist rejection) (#512 R297)", format, len(entries))
		}
	}
}
