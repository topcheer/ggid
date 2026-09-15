package middleware

// (#233 R482) constructor-level fail-closed pins: with an empty internal
// secret, production-family GGID_ENV values must DENY (HTTP 403 / gRPC
// PermissionDenied) instead of the historical warn-and-pass-through;
// dev/test/empty envs keep the legacy pass-through so unit tests and local
// runs that build handlers without a secret keep working.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func r482OKHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestInternalAuth_EmptySecret_ProdEnvFailsClosed_R482(t *testing.T) {
	t.Setenv("GGID_ENV", "production")

	cases := []struct {
		name string
		mw   func(http.Handler) http.Handler
	}{
		{"InternalAuth", InternalAuth(InternalAuthConfig{})},
		{"InternalAuthPaths", InternalAuthPaths(InternalAuthConfig{}, "/internal/x")},
		{"InternalAuthPathOnly", InternalAuthPathOnly(InternalAuthConfig{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/internal/anything", nil)
			w := httptest.NewRecorder()
			tc.mw(r482OKHandler()).ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s: want 403 under production env, got %d", tc.name, w.Code)
			}
		})
	}
}

func TestInternalAuth_EmptySecret_DevEnvPassthrough_R482(t *testing.T) {
	t.Setenv("GGID_ENV", "dev")

	for name, mw := range map[string]func(http.Handler) http.Handler{
		"InternalAuth":         InternalAuth(InternalAuthConfig{}),
		"InternalAuthPaths":    InternalAuthPaths(InternalAuthConfig{}, "/internal/x"),
		"InternalAuthPathOnly": InternalAuthPathOnly(InternalAuthConfig{}),
	} {
		req := httptest.NewRequest(http.MethodGet, "/internal/anything", nil)
		w := httptest.NewRecorder()
		mw(r482OKHandler()).ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: dev env must keep pass-through, got %d", name, w.Code)
		}
	}
}

func TestGRPCInternalAuth_EmptySecret_ProdFailsClosed_R482(t *testing.T) {
	t.Setenv("GGID_ENV", "production")

	unary := GRPCInternalAuthUnary(InternalAuthConfig{})
	_, err := unary(context.Background(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) {
		t.Fatal("handler must not run under prod env with empty secret")
		return nil, nil
	})
	if err == nil || status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unary: want PermissionDenied, got %v", err)
	}

	stream := GRPCInternalAuthStream(InternalAuthConfig{})
	err = stream(nil, nil, &grpc.StreamServerInfo{}, func(any, grpc.ServerStream) error {
		t.Fatal("handler must not run under prod env with empty secret")
		return nil
	})
	if err == nil || status.Code(err) != codes.PermissionDenied {
		t.Fatalf("stream: want PermissionDenied, got %v", err)
	}
}
