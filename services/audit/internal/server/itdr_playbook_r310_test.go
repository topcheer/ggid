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
