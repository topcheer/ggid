package handler

// (#891 R30) pins the policy gRPC tenant gate fail-closed semantics:
// validateTenantFromMetadata must DENY when x-tenant-id metadata is absent
// (the old backward-compat branch trusted the request body tenant), and
// requireTenantMetadata gates writes whose proto carries no tenant field.

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func mdCtx(tenantID string) context.Context {
	if tenantID == "" {
		return context.Background()
	}
	return metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("x-tenant-id", tenantID))
}

func TestValidateTenantFromMetadata_FailClosed_R891(t *testing.T) {
	tenantA := "11111111-1111-1111-1111-111111111111"

	// Metadata missing: must DENY (was: return nil and trust body tenant).
	err := validateTenantFromMetadata(mdCtx(""), tenantA)
	if err == nil || status.Code(err) != codes.PermissionDenied {
		t.Errorf("missing metadata: want PermissionDenied, got %v", err)
	}

	// Mismatch: denied (pre-existing behavior, must not regress).
	err = validateTenantFromMetadata(mdCtx(tenantA), "22222222-2222-2222-2222-222222222222")
	if err == nil || status.Code(err) != codes.PermissionDenied {
		t.Errorf("mismatch: want PermissionDenied, got %v", err)
	}

	// Match: pass.
	if err := validateTenantFromMetadata(mdCtx(tenantA), tenantA); err != nil {
		t.Errorf("match: want nil, got %v", err)
	}
}

func TestRequireTenantMetadata_R891(t *testing.T) {
	if err := requireTenantMetadata(mdCtx("")); err == nil || status.Code(err) != codes.PermissionDenied {
		t.Errorf("missing metadata: want PermissionDenied, got %v", err)
	}
	if err := requireTenantMetadata(mdCtx("11111111-1111-1111-1111-111111111111")); err != nil {
		t.Errorf("present metadata: want nil, got %v", err)
	}
}
