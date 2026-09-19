package server

// (#894 R31) pins the NHI family routing/contract repairs through the real
// mux arms (the /nhi/ subtree IS handleNHIDecommission in the mux, and
// risk-alerts/risk/scan route to handleNHIRisk):
//  1. GET /nhi/{id}/risk is reachable (was an unconditional 405 behind the
//     POST-only subtree handler - the documented per-NHI risk read was dead).
//  2. Wrong-method literal calls 405 (GET /nhi/risk/scan used to be hijacked
//     by the Contains("/risk") arm into a 400 INVALID_ID).
//  3. inventory limit/offset reject junk with 400 (was silent rewrite).

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func riskTestHandler() *HTTPHandler {
	return &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine {
			e := NewNHIRiskEngine()
			e.SetPGRepo(NewNHIRiskPGRepo(nil))
			return e
		}(),
	}
}

func TestNHIRoute_PerNHIRiskReachable_R894(t *testing.T) {
	h := riskTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi/"+uuid.New().String()+"/risk", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()

	// The mux maps the /nhi/ subtree onto handleNHIDecommission; calling it
	// here is the same dispatch a real request takes.
	h.handleNHIDecommission(w, req)

	if w.Code == http.StatusMethodNotAllowed {
		t.Fatalf("per-NHI risk read still 405s behind the subtree handler: %s", w.Body.String())
	}
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 (honest no-data view), got %d: %s", w.Code, w.Body.String())
	}
}

func TestNHIRoute_ScanWrongMethodIs405_R894(t *testing.T) {
	h := riskTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi/risk/scan", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()

	h.handleNHIRisk(w, req)

	// Previously the Contains("/risk") fallback hijacked this into
	// uuid.Parse("risk") -> 400 INVALID_ID.
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET on POST-only /risk/scan must 405, got %d: %s", w.Code, w.Body.String())
	}
}

func TestNHIInventory_RejectsJunkPaging_R894(t *testing.T) {
	h := &HTTPHandler{nhiPGRepo: newNHIPGRepo(nil)}
	for _, q := range []string{"limit=abc", "limit=200abc", "limit=-5", "offset=xyz", "offset=-1"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/nhi?"+q, nil)
		req.Header.Set("X-Scopes", "platform:admin")
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		w := httptest.NewRecorder()
		h.handleNHIInventory(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("query %q: expected 400, got %d: %s", q, w.Code, w.Body.String())
		}
	}
}
