package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#403 R208) SoD violation ledger must be tenant-fail-closed: the in-memory
// store is shared across tenants, so readers without ctx -> 403 and
// foreign-tenant rows are never emitted.
func TestSoDViolationsTenantFailClosed(t *testing.T) {
	s := &HTTPServer{}

	// No tenant ctx -> 403.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies/sod/violations", nil)
	rr := httptest.NewRecorder()
	s.handleSoDViolations(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("sod violations without tenant ctx: got %d want 403 (#403)", rr.Code)
	}

	// Foreign-tenant row in the store must not emit for the caller.
	RecordSoDViolation(uuid.New().String(), "victim-user", []string{"a", "b"}, "rule-1", "conflict")
	req = req.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	rr = httptest.NewRecorder()
	s.handleSoDViolations(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("sod violations with ctx: got %d want 200", rr.Code)
	}
	// The store holds one row but it belongs to a foreign tenant: the
	// response must carry zero entries (list, not null/absent shape).
	body := rr.Body.String()
	if strings.Contains(body, "victim-user") || strings.Contains(body, "rule-1") {
		t.Fatalf("foreign-tenant violation leaked: %s", body)
	}
}
