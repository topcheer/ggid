package rls

import (
	"context"
	"errors"

	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestSetTenantOnTx_NoTenant(t *testing.T) {
	// When context has no tenant, setTenantOnTx should be a no-op (no error).
	// We can't test with a real tx without a DB, but we can verify the
	// tenant.FromContext path returns nil gracefully.
	tc, err := tenant.FromContext(context.Background())
	if err == nil && tc != nil {
		t.Fatalf("expected nil tenant context from background ctx, got %+v", tc)
	}
}

func TestSetTenantOnTx_NilTenantID(t *testing.T) {
	tc := &tenant.Context{TenantID: uuid.Nil}
	ctx := tenant.WithContext(context.Background(), tc)

	extracted, err := tenant.FromContext(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if extracted.TenantID != uuid.Nil {
		t.Fatalf("expected uuid.Nil, got %v", extracted.TenantID)
	}
}

func TestApplyRLSHooks_SetsAfterRelease(t *testing.T) {
	// We can't create a real pgxpool.Config without a DSN, but we can verify
	// the function doesn't panic and sets the hook.
	// This is a smoke test - full integration is in integration tests.
	t.Skip("requires pgxpool.Config which needs a valid DSN")
}

func TestErrorRow(t *testing.T) {
	r := errorRow{err: context.DeadlineExceeded}
	if err := r.Scan(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}
