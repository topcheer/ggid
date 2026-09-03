package middleware

// (#238 R95) regression: the CAE revocation watermark must FAIL CLOSED when
// the watermark lookup returns a real error (Redis outage). Previously
// RevokedBefore collapsed redis.Nil and real errors into "no watermark",
// silently disabling the revocation layer for all tokens during outages.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCAECheckWatermark_LookupErrorFailsClosed(t *testing.T) {
	called := false
	mw := CAECheckWatermark(
		func(ctx context.Context, jti string) bool { return false },
		func(ctx context.Context, tenantID, userID string) (time.Time, bool, error) {
			called = true
			return time.Time{}, false, context.DeadlineExceeded // Redis-down shape
		},
	)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	req = req.WithContext(WithVerifiedClaims(context.Background(), JWTCClaims{
		TenantID: "11111111-1111-1111-1111-111111111111",
		Subject:  "22222222-2222-2222-2222-222222222222",
		IssuedAt: time.Now().Unix(),
	}))
	w := httptest.NewRecorder()
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if !called {
		t.Fatal("#238 watermark lookup must have been consulted")
	}
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("#238 Redis error on watermark must fail closed (401), got %d", w.Code)
	}
}
