package httpserver

// (#617 R40) recertify: caller tenant from header (body value ignored),
// no instant "processed" - the record stays honestly pending.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecertify_TenantFromHeaderNotBody(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/recertify",
		strings.NewReader(`{"manager_id":"44444444-4444-4444-4444-444444444444","tenant_id":"forged","decisions":[{"user_id":"u1","role_id":"r1","action":"keep"}]}`))
	// no header -> 403
	rr := httptest.NewRecorder()
	s.handleRecertify(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("missing tenant header must 403, got %d", rr.Code)
	}
	// header present -> created (fresh request: the first call consumed
	// the body), and the stored record carries the header tenant, not the
	// forged body one
	req = httptest.NewRequest(http.MethodPost, "/api/v1/policies/recertify",
		strings.NewReader(`{"manager_id":"44444444-4444-4444-4444-444444444444","tenant_id":"forged","decisions":[{"user_id":"u1","role_id":"r1","action":"keep"}]}`))
	req.Header.Set("X-Tenant-ID", "33333333-3333-3333-3333-333333333333")
	rr = httptest.NewRecorder()
	s.handleRecertify(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("valid submit must 201, got %d", rr.Code)
	}
	recertStore.RLock()
	var rec *recertificationRecord
	for _, r := range recertStore.records {
		if r.ManagerID == "44444444-4444-4444-4444-444444444444" {
			rec = r
		}
	}
	recertStore.RUnlock()
	if rec == nil {
		t.Fatal("record not stored")
	}
	if rec.TenantID != "33333333-3333-3333-3333-333333333333" {
		t.Fatalf("tenant must come from header, got %q", rec.TenantID)
	}
	if rec.Status != "pending" {
		t.Fatalf("status must stay pending (no instant processed), got %q", rec.Status)
	}
}
