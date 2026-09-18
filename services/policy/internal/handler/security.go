// Package handler provides shared gRPC security utilities for policy handlers.
package handler

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// tenantFromMetadata extracts the caller's tenant ID from gRPC metadata.
// This is set by the gateway (from verified JWT claims) and is the trustworthy
// source of the caller's tenant - request body tenant fields are not.
func tenantFromMetadata(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get("x-tenant-id"); len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

// validateTenantFromMetadata cross-checks the request body tenant_id against
// the gRPC metadata tenant. If metadata is present and differs from the
// request, it returns PermissionDenied. If metadata is absent, the request
// tenant cannot be cross-checked - trusting the body would let any
// in-cluster caller that omits metadata act under an arbitrary tenant
// (#891 R30: the old backward-compat branch was fail-open). The gateway
// always injects x-tenant-id on its HTTP path, so absence here means a
// direct gRPC call that skipped the trusted tenant source.
func validateTenantFromMetadata(ctx context.Context, reqTenantID string) error {
	mdTenant := tenantFromMetadata(ctx)
	if mdTenant == "" {
		return status.Error(codes.PermissionDenied, "tenant metadata missing: x-tenant-id required")
	}
	if mdTenant != reqTenantID {
		return status.Error(codes.PermissionDenied, "tenant mismatch: request tenant does not match caller tenant")
	}
	return nil
}

// requireTenantMetadata (#891 R30) gates gRPC writes whose request proto
// carries no tenant field (Grant/Revoke permissions): the caller tenant can
// only come from trusted metadata, so absence is PermissionDenied.
func requireTenantMetadata(ctx context.Context) error {
	if tenantFromMetadata(ctx) == "" {
		return status.Error(codes.PermissionDenied, "tenant metadata missing: x-tenant-id required")
	}
	return nil
}
