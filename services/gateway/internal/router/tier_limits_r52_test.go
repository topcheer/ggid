package router

// (#654 R52) tier PUT must reject phantom enum keys and out-of-bound
// numbers (0 = unlimited in existing semantics). Claims injected via
// WithVerifiedClaims per the gateway test convention.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/middleware"
)

func TestTierLimits_EnumAndBounds(t *testing.T) {
	gw := &Gateway{multiDimLimiter: middleware.NewMultiDimRateLimiter(nil)}
	put := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		req = req.WithContext(middleware.WithVerifiedClaims(req.Context(), middleware.JWTCClaims{
			Subject: "admin-1",
			Scopes:  []string{"platform:admin"},
		}))
		w := httptest.NewRecorder()
		gw.handleUpdateRateLimit(w, req)
		return w
	}
	if w := put("/api/v1/gateway/rate-limits/platinum", `{"burst_per_min":{"tenant":100}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("phantom tier must 400, got %d: %s", w.Code, w.Body.String())
	}
	if w := put("/api/v1/gateway/rate-limits/pro", `{"burst_per_min":{"tenant":0}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero burst (unlimited!) must 400, got %d: %s", w.Code, w.Body.String())
	}
	if w := put("/api/v1/gateway/rate-limits/pro", `{"burst_per_min":{"tenant":100},"sustained_per_hour":{"tenant":1000}}`); w.Code != http.StatusOK {
		t.Fatalf("valid input must 200 with live limiter, got %d: %s", w.Code, w.Body.String())
	}
}
