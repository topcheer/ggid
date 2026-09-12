package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// (#544 R313) three validation companions: risk-notify rejects unknown
// event_type (was: default arm accepted garbage as severity-low "sent"),
// throttle-status rejects unknown action (was: no-op + PG write-through +
// fabricated 200), api-key create rejects expired/far-future expires_at
// (was: born-dead keys minted).
func TestValidationGates_R313(t *testing.T) {
	// V1: garbage event_type -> 400 (was 200 {"status":"sent"}).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/risk-notify",
		strings.NewReader(`{"user_id":"u1","event_type":"newdevice"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	rr := httptest.NewRecorder()
	(&Handler{}).handleRiskNotify(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("risk-notify unknown event_type must be 400, got %d (#544 V1 R313)", rr.Code)
	}

	// V2: unknown action -> 400 before the write-through (was 200 state echo).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/throttle-status",
		strings.NewReader(`{"user_id":"11111111-1111-1111-1111-111111111111","action":"clear"}`))
	rr = httptest.NewRecorder()
	(&Handler{}).handleThrottleStatus(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("throttle unknown action must be 400, got %d (#544 V2 R313)", rr.Code)
	}

	// V4: expired/far-future expires_at rejected (was minted born-dead);
	// validated via the extracted helper (the handler 503s without a pool
	// before reaching the arm).
	now := time.Now().UTC()
	if _, msg := validateAPIKeyExpiry("2006-01-01T00:00:00Z", now); msg != "expires_at must be in the future" {
		t.Fatalf("expired expires_at must be rejected, got %q (#544 V4 R313)", msg)
	}
	if _, msg := validateAPIKeyExpiry("9999-01-01T00:00:00Z", now); msg != "expires_at exceeds the 3650-day maximum" {
		t.Fatalf("far-future expires_at must be rejected, got %q (#544 V4 R313)", msg)
	}
	if _, msg := validateAPIKeyExpiry("not-a-date", now); msg == "" {
		t.Fatalf("malformed expires_at must be rejected (#544 V4 R313)")
	}
	if _, msg := validateAPIKeyExpiry(now.Add(24*time.Hour).Format(time.RFC3339), now); msg != "" {
		t.Fatalf("valid expires_at must pass, got %q (#544 V4 R313)", msg)
	}
}
