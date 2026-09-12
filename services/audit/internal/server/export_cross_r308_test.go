package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#528 D4 R308) export schedule Format is enum-gated (json|csv, mirroring
// the custom_report canon) and Destination is shape-capped (max 32) - both
// were accepted verbatim into the echoed schedule.
func TestExportSchedule_FormatDestinationGates_R308(t *testing.T) {
	s := &HTTPServer{}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/export-schedules", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		s.handleExportSchedule(rr, req)
		return rr.Code
	}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{{
		name: "format exe rejected", body: `{"format":"exe"}`, want: http.StatusBadRequest,
	}, {
		name: "format csv accepted", body: `{"format":"csv"}`, want: http.StatusCreated,
	}, {
		name: "destination overlong rejected", body: `{"destination":"` + strings.Repeat("x", 33) + `"}`, want: http.StatusBadRequest,
	}, {
		name: "destination s3 accepted", body: `{"destination":"s3"}`, want: http.StatusCreated,
	}} {
		if got := post(tc.body); got != tc.want {
			t.Fatalf("%s: got %d want %d (#528 D4 R308)", tc.name, got, tc.want)
		}
	}
}

// (#528 D5 R308) cross-correlate ExternalEvents is capped at 1000 elements
// (usage canon #506 R293): a 1MB body carries thousands of minimal objects
// and each third one fabricates an echoed incident (CPU+alloc amplification).
func TestCrossCorrelate_ExternalEventsCap_R308(t *testing.T) {
	s := &HTTPServer{}
	mk := func(n int) string {
		var b strings.Builder
		b.WriteString(`{"external_events":[`)
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"id":"e","source":"siem"}`)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	for _, tc := range []struct {
		name string
		n    int
		want int
	}{{
		name: "1001 events rejected", n: 1001, want: http.StatusBadRequest,
	}, {
		name: "1000 events accepted", n: 1000, want: http.StatusOK,
	}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/cross-system-correlate", strings.NewReader(mk(tc.n)))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		s.handleCrossSystemCorrelate(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#528 D5 R308)", tc.name, rr.Code, tc.want)
		}
	}
}

// (#561 F4 R320) the download Content-Disposition filename is sanitized to
// a conservative charset - parameter-injection characters never reach the
// header value.
func TestExportDownload_FilenameSanitized_R320(t *testing.T) {
	if got := sanitizeExportFilename(`a"; filename="x.exe; size=9`); strings.ContainsAny(got, `";=`) {
		t.Fatalf("sanitize left unsafe chars: %q (#561 F4 R320)", got)
	}
	if got := sanitizeExportFilename("非常长的文件名"); got != "export" {
		t.Fatalf("non-ASCII fallback: got %q want export (#561 F4 R320)", got)
	}
	if got := sanitizeExportFilename("quarterly_report-2026.Q3"); got != "quarterly_report-2026.Q3" {
		t.Fatalf("benign name mangled: got %q (#561 F4 R320)", got)
	}
}
