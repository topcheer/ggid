package httpserver

// (#938 R51) ITDR detection status flips (acknowledge / resolve incl.
// false_positive) are forensics-destroying mutations on tenant detection
// rows and must be admin-gated like every other ITDR mutation face (#663
// canon; detection triage data is tenant-scoped so the #826
// tenantAdminScopeAny gate applies, matching the rest of this package's
// mutation gates).
//
// Legs:
//  1. acknowledge without admin scope -> 403
//  2. resolve without admin scope     -> 403
//  3. acknowledge with tenant:admin   -> passes the gate (any non-403 code;
//     the request carries a malformed ID so the handler 400s after the gate)
//  4. resolve with security:admin     -> passes the gate (same pattern)

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestITDRDetectionStatus_RequiresAdminScope_R938(t *testing.T) {
	s := &HTTPServer{}

	cases := []struct {
		name    string
		call    func(req *http.Request, w *httptest.ResponseRecorder)
		scopes  string
		want403 bool
	}{
		{"acknowledge no scope", func(req *http.Request, w *httptest.ResponseRecorder) {
			s.handleITDRAcknowledge(w, req)
		}, "", true},
		{"resolve no scope", func(req *http.Request, w *httptest.ResponseRecorder) {
			s.handleITDRResolve(w, req)
		}, "", true},
		{"acknowledge tenant:admin passes gate", func(req *http.Request, w *httptest.ResponseRecorder) {
			s.handleITDRAcknowledge(w, req)
		}, "tenant:admin", false},
		{"resolve security:admin passes gate", func(req *http.Request, w *httptest.ResponseRecorder) {
			s.handleITDRResolve(w, req)
		}, "security:admin", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Malformed detection ID: after the gate the handler 400s on
			// uuid.Parse - proving the gate was passed, not skipped.
			req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/detections/not-a-uuid/acknowledge", nil)
			if strings.HasSuffix(tc.name, "resolve") || strings.Contains(tc.name, "resolve") {
				req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/detections/not-a-uuid/resolve", nil)
				req.Header.Set("Content-Type", "application/json")
				req.Body = http.NoBody
			}
			if tc.scopes != "" {
				req.Header.Set("X-Scopes", tc.scopes)
			}
			w := httptest.NewRecorder()
			tc.call(req, w)
			if tc.want403 && w.Code != http.StatusForbidden {
				t.Fatalf("expected 403, got %d (body %s)", w.Code, w.Body.String())
			}
			if !tc.want403 && w.Code == http.StatusForbidden {
				t.Fatalf("admin scope must pass the gate, got 403 (body %s)", w.Body.String())
			}
		})
	}
}
