package httpserver

// (R55 #NEW) export?format=csv vs format=json are two arms of the same
// query (http.go handleExport): the CSV arm formatted created_at with
// RFC3339 (seconds) while the JSON arm marshals the bare time.Time
// (RFC3339Nano, microseconds) - the same event produced DIFFERENT
// created_at strings per arm, so SIEM joins on the string failed.

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

func TestExportCSVMatchesJSONCreatedAt_R55(t *testing.T) {
	created := time.Date(2026, 9, 17, 12, 34, 56, 123456000, time.UTC)
	e := &domain.AuditEvent{
		ID:        uuid.New(),
		CreatedAt: created,
		Action:    "user.login",
		Result:    "success",
	}

	w := httptest.NewRecorder()
	writeAuditCSV(w, []*domain.AuditEvent{e})

	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("CSV output incomplete: %q", w.Body.String())
	}
	fields := strings.Split(lines[1], ",")
	if len(fields) < 2 {
		t.Fatalf("CSV row fields: %v", fields)
	}
	csvCreatedAt := strings.Trim(fields[1], `"`)
	if csvCreatedAt == "" || csvCreatedAt == "created_at" {
		t.Fatalf("CSV created_at missing: %v", fields)
	}

	// The JSON arm marshals the bare time.Time.
	jsonBytes, err := json.Marshal(eventToJSON(e)["created_at"])
	if err != nil {
		t.Fatalf("marshal json arm created_at: %v", err)
	}
	jsonCreatedAt := strings.Trim(string(jsonBytes), `"`)

	if csvCreatedAt != jsonCreatedAt {
		t.Fatalf("same event, different created_at per arm: csv=%q json=%q (must be identical strings)",
			csvCreatedAt, jsonCreatedAt)
	}
	if !strings.Contains(csvCreatedAt, "56.123456") {
		t.Fatalf("microsecond precision must survive both arms: %q", csvCreatedAt)
	}
}
