package httpserver

// (#614 R39) this handler was the only zero-tenant-gate mutation file in
// the audit mux: cross-tenant read (GET) and cross-tenant delete. Pins the
// gate, the scoped read, and the ownership-checked delete.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScheduleCollect_TenantGated(t *testing.T) {
	s := &HTTPServer{}
	// no tenant header, no platform scope -> 403 on every method
	for _, m := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		w := httptest.NewRecorder()
		s.handleScheduleCollect(w, httptest.NewRequest(m, "/api/v1/audit/compliance/schedule-collect", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s without tenant must 403, got %d", m, w.Code)
		}
	}
}

func TestScheduleCollect_CrossTenantIsolated(t *testing.T) {
	s := &HTTPServer{}
	mk := func(tenant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/schedule-collect",
			bytes.NewReader([]byte(`{"framework":"soc2","frequency":"weekly"}`)))
		req.Header.Set("X-Tenant-ID", tenant)
		w := httptest.NewRecorder()
		s.handleScheduleCollect(w, req)
		return w
	}
	if w := mk("11111111-1111-1111-1111-111111111111"); w.Code != http.StatusCreated {
		t.Fatalf("tenant A create must 201, got %d", w.Code)
	}
	if w := mk("22222222-2222-2222-2222-222222222222"); w.Code != http.StatusCreated {
		t.Fatalf("tenant B create must 201, got %d", w.Code)
	}

	// tenant A lists: sees only its own
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/schedule-collect", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	s.handleScheduleCollect(w, req)
	if w.Code != http.StatusOK || bytes.Count(w.Body.Bytes(), []byte("11111111-1111-1111-1111-111111111111")) != 1 {
		t.Fatalf("tenant A must see exactly 1 own schedule: %s", w.Body.String())
	}

	// tenant A deletes tenant B's schedule id -> must fail
	collectScheduleStore.RLock()
	var bid string
	for id, sched := range collectScheduleStore.schedules {
		if sched.TenantID == "22222222-2222-2222-2222-222222222222" {
			bid = id
		}
	}
	collectScheduleStore.RUnlock()
	if bid == "" {
		t.Fatal("setup: tenant B schedule missing")
	}
	del := httptest.NewRequest(http.MethodDelete, "/api/v1/audit/compliance/schedule-collect?id="+bid, nil)
	del.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w = httptest.NewRecorder()
	s.handleScheduleCollect(w, del)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant delete must 404, got %d", w.Code)
	}
}

// (R482 sa-50 F4) enum/bounds pins: framework must 400 on unknown values
// (evidence-package twin canon), frequency must not be silently normalized
// to weekly, and control_ids carry count + per-entry caps.
func TestScheduleCollect_EnumAndBounds_R482(t *testing.T) {
	s := &HTTPServer{}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/schedule-collect",
			bytes.NewReader([]byte(body)))
		req.Header.Set("X-Tenant-ID", "33333333-3333-3333-3333-333333333333")
		w := httptest.NewRecorder()
		s.handleScheduleCollect(w, req)
		return w.Code
	}
	if c := post(`{"framework":"iso27001","frequency":"weekly"}`); c != http.StatusBadRequest {
		t.Fatalf("unknown framework must 400, got %d", c)
	}
	if c := post(`{"framework":"soc2","frequency":"hourly"}`); c != http.StatusBadRequest {
		t.Fatalf("unknown frequency must 400 (was silently weekly), got %d", c)
	}
	many := `{"framework":"soc2","frequency":"weekly","control_ids":[` + repeatQuoted(101) + `]}`
	if c := post(many); c != http.StatusBadRequest {
		t.Fatalf("101 control_ids must 400, got %d", c)
	}
	long := strings.Repeat("c", 65)
	if c := post(`{"framework":"soc2","frequency":"weekly","control_ids":["` + long + `"]}`); c != http.StatusBadRequest {
		t.Fatalf("65-char control_id must 400, got %d", c)
	}
	if c := post(`{"framework":"gdpr","frequency":"daily","control_ids":["CC1.1"]}`); c != http.StatusCreated {
		t.Fatalf("valid create must 201, got %d", c)
	}
}

func repeatQuoted(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `"CC1.1"`
	}
	return strings.Join(parts, ",")
}
