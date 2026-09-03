package middleware

// (#120 R50) Regression: the issued-at revocation watermark closes the
// RevokeUser TOCTOU - tokens minted between JTI enumeration and the blanket
// DB revoke escaped the ZSET blocklist for their full TTL.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func reqWithClaims(claims JWTCClaims) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	return r.WithContext(context.WithValue(r.Context(), claimsKey, claims))
}

func TestCAECheckWatermark_RevokeRace(t *testing.T) {
	wm := time.Now().UTC()
	mw := CAECheckWatermark(
		func(ctx context.Context, jti string) bool { return false }, // ZSET: not listed
		func(ctx context.Context, tenant, user string) (time.Time, bool, error) {
			return wm, true, nil // watermark recorded
		})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

	// Token minted BEFORE the watermark (the racing login): must be rejected
	// even though its JTI never entered the ZSET.
	req := reqWithClaims(JWTCClaims{Subject: "u1", TenantID: "t1", IssuedAt: wm.Unix()})
	rec := httptest.NewRecorder()
	mw(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("pre-watermark token: got %d want 401 (#120)", rec.Code)
	}

	// Token minted AFTER the watermark (post-revocation re-login): allowed.
	req = reqWithClaims(JWTCClaims{Subject: "u1", TenantID: "t1", IssuedAt: wm.Add(time.Minute).Unix()})
	rec = httptest.NewRecorder()
	mw(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("post-watermark token: got %d want 200 (#120)", rec.Code)
	}
}

func TestCAECheckWatermark_NoWatermarkFallsBackToZSET(t *testing.T) {
	mw := CAECheckWatermark(
		func(ctx context.Context, jti string) bool { return true },
		func(ctx context.Context, tenant, user string) (time.Time, bool, error) {
			return time.Time{}, false, nil
		})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	rec := httptest.NewRecorder()
	mw(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("no-claims request must pass through, got %d", rec.Code)
	}
}
