package middleware

// (R145 ledger) CAECheckWatermarkPipelined: the watermark GET and jti
// ZScore run in one pipelined round trip; the middleware must preserve
// the exact fail-closed and rejection semantics of the two-func variant:
// watermark reject (iat <= wm), jti reject, error fail-closed (#238 R95),
// and pass-through when neither is revoked.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCAECheckWatermarkPipelined_Semantics(t *testing.T) {
	// Token under test is issued now-60s; a watermark at now-30s covers it
	// (iat <= wm) for the rejection case.
	wm := time.Now().Add(-30 * time.Second).UTC()

	cases := []struct {
		name  string
		check func(ctx context.Context, tenantID, userID, jti string) (time.Time, bool, bool, error)
		want  int
	}{
		{
			name: "watermark rejects token issued at or before it",
			check: func(ctx context.Context, _, _, _ string) (time.Time, bool, bool, error) {
				return wm, true, false, nil
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "jti revoked rejects",
			check: func(ctx context.Context, _, _, _ string) (time.Time, bool, bool, error) {
				return time.Time{}, false, true, nil
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "check error fails closed (#238 R95)",
			check: func(ctx context.Context, _, _, _ string) (time.Time, bool, bool, error) {
				return time.Time{}, false, false, context.DeadlineExceeded
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "clean pass-through",
			check: func(ctx context.Context, _, _, _ string) (time.Time, bool, bool, error) {
				return time.Time{}, false, false, nil
			},
			want: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			check := func(ctx context.Context, tid, uid, jti string) (time.Time, bool, bool, error) {
				called = true
				return tc.check(ctx, tid, uid, jti)
			}
			handler := CAECheckWatermarkPipelined(check)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
			ctx := WithVerifiedClaims(req.Context(), JWTCClaims{
				TenantID: "11111111-1111-1111-1111-111111111111",
				Subject:  "22222222-2222-2222-2222-222222222222",
				IssuedAt: time.Now().Add(-time.Minute).Unix(), // after wm, jti present
			})
			ctx = context.WithValue(ctx, JTIKey, "jti-1")
			req = req.WithContext(ctx)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if !called {
				t.Fatal("check never invoked")
			}
			if w.Code != tc.want {
				t.Errorf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}
