package service

import (
	"context"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#173 R69) Regression: tenantIDFromHTTPRequest used to read ONLY this
// package's private TenantCtxKey, which no production code ever writes (the
// handler package writes its own same-named type = different Go key). The
// resolver must read the LIVE ggidtenant context that handleRoleByID /
// handleAssignRole inject, otherwise every by-ID method resolves uuid.Nil
// and the whole role-management REST surface 404s.
func TestTenantIDFromHTTPRequest_ReadsLiveTenantContext(t *testing.T) {
	tid := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: tid})
	if got := tenantIDFromHTTPRequest(ctx); got != tid {
		t.Fatalf("resolver must read ggidtenant context: got %v want %v", got, tid)
	}

	// No tenant context at all -> uuid.Nil (fail-closed: strict repo filter
	// then 404s rather than crossing tenants).
	if got := tenantIDFromHTTPRequest(context.Background()); got != uuid.Nil {
		t.Fatalf("empty context must resolve uuid.Nil, got %v", got)
	}
}
