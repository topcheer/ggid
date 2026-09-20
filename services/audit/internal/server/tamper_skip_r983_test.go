package httpserver

// (#983 R67) tamper-check fail-closed coverage: a tenant whose chain events
// could not be LOADED (here: dead pool with an explicit tenant_id param, so
// the tenant list query is skipped) must not be reported as verified. The
// old response claimed is_clean=true over the surviving tenants and
// reported the requested tenant count as checked.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestTamperCheck_SkippedTenantFailsClosed_R983(t *testing.T) {
	tenant := uuid.New()
	s := &HTTPServer{pool: tamperDeadPool(t)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/tamper-check?tenant_id="+tenant.String(), nil)
	req.Header.Set("X-Tenant-ID", tenant.String())
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	s.handleTamperCheck(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 verdict envelope, got %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		IsClean        bool `json:"is_clean"`
		TenantsChecked int  `json:"tenants_checked"`
		TenantsSkipped int  `json:"tenants_skipped"`
		AlertTriggered bool `json:"alert_triggered"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if body.IsClean {
		t.Fatal("is_clean must be false when the tenant could not be verified (was vacuously true)")
	}
	if body.TenantsChecked != 0 || body.TenantsSkipped != 1 {
		t.Fatalf("expected checked=0 skipped=1, got checked=%d skipped=%d", body.TenantsChecked, body.TenantsSkipped)
	}
	if body.AlertTriggered {
		t.Fatal("degraded coverage is not tamper evidence; alert must not fire")
	}
}
