package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#535 R310) the playbook write path mirrors validateCompositeRule:
// steps cap, action whitelist, delay bounds. Previously accepted any
// Steps payload verbatim.
func TestITDRPlaybook_ValidationGates_R310(t *testing.T) {
	s := &HTTPServer{}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/playbooks", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		s.handleITDRPlaybooks(rr, req)
		return rr.Code
	}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{{
		name: "101 steps rejected", body: `{"name":"pb","trigger":"high","steps":[` + repeatSteps(101) + `]}`, want: http.StatusBadRequest,
	}, {
		name: "unknown action rejected", body: `{"name":"pb","trigger":"high","steps":[{"order":1,"action":"rm -rf","target":"u"}]}`, want: http.StatusBadRequest,
	}, {
		name: "delay over bound rejected", body: `{"name":"pb","trigger":"high","steps":[{"order":1,"action":"notify_soc","target":"u","delay_seconds":86401}]}`, want: http.StatusBadRequest,
	}, {
		name: "valid playbook accepted", body: `{"name":"pb","trigger":"high","steps":[{"order":1,"action":"notify_soc","target":"u","delay_seconds":60}]}`, want: http.StatusCreated,
	}} {
		if got := post(tc.body); got != tc.want {
			t.Fatalf("%s: got %d want %d (#535 R310)", tc.name, got, tc.want)
		}
	}
}

func repeatSteps(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"order":1,"action":"notify_soc","target":"u"}`)
	}
	return b.String()
}

// (#534 B3 R310) dashboard/widget ids are free-form string keys - the shape
// gate rejects empty or overlong ids instead of flowing them into
// StoreJSON/list predicates (sibling compliance_widget parses; dashboards
// have no uuid canon, so shape-cap only).
func TestDashboardWidgets_IDShapeGate_R310(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/dashboards//widgets", strings.NewReader(`{"title":"t"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.handleDashboardWidgets(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("empty dashboard id must answer 400, got %d (#534 B3 R310)", rr.Code)
	}
}

// (#541 R312) both ITDR switches had no default case - PATCH fell through
// writing nothing (net/http answers 200 empty = fabricated success); the
// composite DELETE discarded the repo error and always emitted 204.
func TestITDRMethodGuardAndHonestDelete_R312(t *testing.T) {
	s := &HTTPServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/audit/itdr/composite-rules", s.handleITDRComposite)
	mux.HandleFunc("/api/v1/audit/itdr/playbooks", s.handleITDRPlaybooks)

	// PATCH on both routes -> 405 (was: empty 200).
	for _, path := range []string{"/api/v1/audit/itdr/composite-rules", "/api/v1/audit/itdr/playbooks"} {
		req := httptest.NewRequest(http.MethodPatch, path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("PATCH %s must be 405, got %d (#541 R312)", path, rr.Code)
		}
	}

	// DELETE on the in-memory arm for a missing id -> 404 (was: 204).
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/audit/itdr/composite-rules/nope", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing composite rule must be 404, got %d (#541 R312)", rr.Code)
	}
}
