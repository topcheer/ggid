package httpserver

// (#551 C8a R32) export schedule RetentionDays only defaulted on ==0 with no
// bounds, while the canon siblings enforce 30..3650.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExportSchedule_RetentionBounds(t *testing.T) {
	s := NewHTTPServer(nil)
	for _, body := range []string{
		`{"format":"csv","schedule_cron":"0 2 * * *","retention_days":1}`,
		`{"format":"csv","schedule_cron":"0 2 * * *","retention_days":99999}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/exports/schedule", strings.NewReader(body))
		s.handleExportSchedule(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("retention %s must 400, got %d", body, w.Code)
		}
	}
}
