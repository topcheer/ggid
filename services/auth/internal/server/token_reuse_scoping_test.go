package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#485 R275) GET must be tenant-scoped: a caller's X-Tenant-ID only ever
// sees events stamped with the same tenant (cross-tenant read closed).
func TestTokenReuseCheck_TenantScoped(t *testing.T) {
	h := &Handler{}

	// Seed two events for different tenants via the POST arm.
	seed := func(tenant string) {
		body := `{"token_id":"tk-` + tenant + `","user_id":"u-` + tenant + `","event_type":"revoked_reuse"}`
		req := httptest.NewRequest("POST", "/api/v1/auth/token-reuse-check", strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", tenant)
		w := httptest.NewRecorder()
		h.handleTokenReuseCheck(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("seed %s: status %d", tenant, w.Code)
		}
	}
	seed("tenant-a")
	seed("tenant-b")

	// tenant-a must see ONLY its own event.
	req := httptest.NewRequest("GET", "/api/v1/auth/token-reuse-check?hours=24", nil)
	req.Header.Set("X-Tenant-ID", "tenant-a")
	w := httptest.NewRecorder()
	h.handleTokenReuseCheck(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status %d", w.Code)
	}
	var resp struct {
		Events []struct {
			TenantID string `json:"tenant_id"`
			TokenID  string `json:"token_id"`
		} `json:"suspicious_reuses"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Events) != 1 {
		t.Fatalf("expected 1 event for tenant-a, got %d", len(resp.Events))
	}
	if resp.Events[0].TenantID != "tenant-a" || resp.Events[0].TokenID != "tk-tenant-a" {
		t.Errorf("wrong event leaked: %+v", resp.Events[0])
	}
}
