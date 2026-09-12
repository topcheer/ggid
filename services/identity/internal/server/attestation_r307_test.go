package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#528 D2 R307) ExpiryDays is capped at 3650 mirroring the retention
// canon: unbounded values overflow int64 nanoseconds at ~106,751 days
// (wrapping negative = already-expired attestation) and were persisted
// via the tenant-bound map write. Boundary table.
func TestAttest_ExpiryDaysCap_R307(t *testing.T) {
	h := &HTTPHandler{} // nil identityPolicyMap -> unwired-store path answers 201

	for _, tc := range []struct {
		name       string
		expiryDays string
		want       int
	}{{
		name: "overflow-scale value rejected", expiryDays: `100000`, want: http.StatusBadRequest,
	}, {
		name: "just above cap rejected", expiryDays: `3651`, want: http.StatusBadRequest,
	}, {
		name: "boundary 3650 accepted", expiryDays: `3650`, want: http.StatusCreated,
	}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/me/attest",
			strings.NewReader(`{"expiry_days":`+tc.expiryDays+`}`))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.handleAttest(context.Background(), uuid.New(), rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#528 D2 R307)", tc.name, rr.Code, tc.want)
		}
	}
}
