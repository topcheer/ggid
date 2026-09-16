package httpserver

import (
	"encoding/json"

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
		// (#780 R503) playbooks are now an admin-gated mutation face
		// (#635 canon); the gate runs before the validation gates.
		req.Header.Set("X-Scopes", "platform:admin")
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

// (#780 R503) playbook mutations are admin-gated (#635 canon), the SOAR PUT
// delegate arm actually updates, and the SOAR test endpoint answers 501
// instead of a canned "tested".
func TestITDRPlaybook_AdminGateAndSOARArms_R503(t *testing.T) {
	s := &HTTPServer{}

	// Ungated POST must be rejected before any validation runs.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/playbooks",
		strings.NewReader(`{"name":"pb","trigger":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.handleITDRPlaybooks(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("ungated POST: got %d want 403", rr.Code)
	}

	// Gated create, then PUT via the SOAR delegate shape (?id=).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/itdr/playbooks",
		strings.NewReader(`{"name":"pb","trigger":"high","steps":[{"order":1,"action":"notify_soc","target":"u","delay_seconds":60}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	s.handleITDRPlaybooks(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("gated POST: got %d want 201: %s", rr.Code, rr.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("created playbook unmarshal: %v id=%q", err, created.ID)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/playbooks?id="+created.ID,
		strings.NewReader(`{"name":"pb2","trigger":"critical","steps":[{"order":1,"action":"notify_soc","target":"u","delay_seconds":30}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	s.handleITDRPlaybooks(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT via delegate: got %d want 200: %s", rr.Code, rr.Body.String())
	}
	var updated struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &updated); err != nil || updated.Name != "pb2" {
		t.Fatalf("PUT did not update: %v name=%q", err, updated.Name)
	}

	// Unknown id: 404, not a silent overwrite.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/audit/itdr/playbooks?id=nope",
		strings.NewReader(`{"name":"x","trigger":"high"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	s.handleITDRPlaybooks(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("PUT unknown id: got %d want 404", rr.Code)
	}
}

func TestSOARPlaybookTest_501_R503(t *testing.T) {
	s := &HTTPServer{}
	// The SOAR test arm is POST /playbooks/:id (len-2 path), not /:id/test.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/soar/playbooks/abc", nil)
	rr := httptest.NewRecorder()
	s.handleSOARRoute(rr, req)
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("playbook test: got %d want 501", rr.Code)
	}
}
