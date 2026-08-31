package httpserver

// (#91 R40) Regression: audit event-subscription POST must validate the
// delivery enum and the callback_url (reusing the alert-webhook SSRF
// validator), and cap the filter map size.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func subReq91(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/events/subscribe", strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	return req
}

func TestEventSubscription_DeliveryEnumAndCallbackURL(t *testing.T) {
	s := &HTTPServer{}

	// Invalid delivery enum: 400.
	rr := httptest.NewRecorder()
	s.handleEventSubscription(rr, subReq91(`{"delivery":"carrier-pigeon"}`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bad delivery: got %d want 400 (#91)", rr.Code)
	}

	// callback delivery without URL: 400.
	rr = httptest.NewRecorder()
	s.handleEventSubscription(rr, subReq91(`{"delivery":"callback"}`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("callback without url: got %d want 400 (#91)", rr.Code)
	}

	// SSRF-class URLs rejected via validateWebhookURL.
	for _, u := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1:8080/internal",
		"ftp://example.com/hook",
		"http://10.0.0.5/admin",
	} {
		rr = httptest.NewRecorder()
		s.handleEventSubscription(rr, subReq91(`{"delivery":"callback","callback_url":"`+u+`"}`))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("ssrf url %s: got %d want 400 (#91)", u, rr.Code)
		}
	}

	// sse delivery (default) with no callback_url: accepted (201).
	rr = httptest.NewRecorder()
	s.handleEventSubscription(rr, subReq91(`{}`))
	if rr.Code != http.StatusCreated {
		t.Fatalf("sse default: got %d want 201 (#91)", rr.Code)
	}
}

func TestEventSubscription_FilterCapped(t *testing.T) {
	s := &HTTPServer{}
	big := `{"filter":{`
	for i := 0; i < 40; i++ {
		if i > 0 {
			big += ","
		}
		big += `"k` + string(rune('a'+i%26)) + string(rune('0'+i/26)) + `":1`
	}
	big += `}}`
	rr := httptest.NewRecorder()
	s.handleEventSubscription(rr, subReq91(big))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("40-key filter: got %d want 400 (#91)", rr.Code)
	}
}
