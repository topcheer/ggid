package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// (#sa-49 R44) A bad or missing timestamp must be an honest 400. The
// historical ts, _ = time.Parse silently zero-valued the timestamp, which
// sorted to the front, hit timeDiff <= 0 pairs and fabricated
// is_detected:false / "allow" - an input-format error flipped a risk verdict.
func TestDetectImpossibleTravel_BadTimestampRejected(t *testing.T) {
	h := &Handler{}
	body := `{"user_id":"u1","login_events":[` +
		`{"latitude":51.5,"longitude":-0.12,"timestamp":"2026-09-20 10:00:00","city":"London","country":"GB"},` +
		`{"latitude":40.7,"longitude":-74.0,"timestamp":"2026-09-20T10:01:00Z","city":"NYC","country":"US"}]}`
	rec := httptest.NewRecorder()
	h.handleDetectImpossibleTravel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/detect-impossible-travel", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-RFC3339 timestamp must be 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "login_event[0]") {
		t.Fatalf("error must name the offending event index, got: %s", rec.Body.String())
	}
}

func TestDetectImpossibleTravel_MissingTimestampRejected(t *testing.T) {
	h := &Handler{}
	body := `{"user_id":"u1","login_events":[` +
		`{"latitude":51.5,"longitude":-0.12,"city":"London","country":"GB"},` +
		`{"latitude":40.7,"longitude":-74.0,"timestamp":"2026-09-20T10:01:00Z","city":"NYC","country":"US"}]}`
	rec := httptest.NewRecorder()
	h.handleDetectImpossibleTravel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/detect-impossible-travel", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing timestamp must be 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// Positive control: with valid timestamps, London->NYC one minute apart is
// impossible travel (~5,570 km in 1/60 h) and must still be detected.
func TestDetectImpossibleTravel_ValidEventsStillDetect(t *testing.T) {
	h := &Handler{}
	body := `{"user_id":"u1","login_events":[` +
		`{"latitude":51.5,"longitude":-0.12,"timestamp":"2026-09-20T10:00:00Z","city":"London","country":"GB"},` +
		`{"latitude":40.7,"longitude":-74.0,"timestamp":"2026-09-20T10:01:00Z","city":"NYC","country":"US"}]}`
	rec := httptest.NewRecorder()
	h.handleDetectImpossibleTravel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/detect-impossible-travel", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid request must be 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"is_detected":true`) {
		t.Fatalf("London->NYC in 1min must be detected, got: %s", rec.Body.String())
	}
}

// Same-city events minutes apart: no detection, unix-float timestamp form
// stays accepted.
func TestDetectImpossibleTravel_SameCityFloatTSAllowed(t *testing.T) {
	h := &Handler{}
	base := time.Date(2026, 9, 20, 10, 0, 0, 0, time.UTC)
	body := `{"user_id":"u1","login_events":[` +
		`{"latitude":51.5,"longitude":-0.12,"timestamp":` + strconv.FormatInt(base.Unix(), 10) + `,"city":"London","country":"GB"},` +
		`{"latitude":51.51,"longitude":-0.13,"timestamp":` + strconv.FormatInt(base.Add(30*time.Minute).Unix(), 10) + `,"city":"London","country":"GB"}]}`
	rec := httptest.NewRecorder()
	h.handleDetectImpossibleTravel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/detect-impossible-travel", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid request must be 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"is_detected":false`) {
		t.Fatalf("same-city 30min apart must not be detected, got: %s", rec.Body.String())
	}
}

// same tests below use strconv directly; helper removed (itoan clashes with
// password_strength_api.go's itoa(n int)).
