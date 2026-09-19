package httpserver

// (#910 R42) Regression: the audit webhook deliveries/delivery-retry
// handlers previously answered 200 with a fabricated empty list and a
// fabricated "retrying" confirmation. No delivery store exists - both must
// stay honest 501.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebhookDeliveryPair_Honest501_R910(t *testing.T) {
	s := &HTTPServer{svc: nil}

	w := httptest.NewRecorder()
	s.handleWebhookDeliveries(w, httptest.NewRequest(http.MethodGet, "/api/v1/webhooks/wh-1/deliveries", nil), "wh-1")
	if w.Code != http.StatusNotImplemented {
		t.Errorf("deliveries: want 501, got %d body=%s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); strings.Contains(body, `"count":0`) {
		t.Errorf("deliveries: fabricated empty-list shape leaked: %s", body)
	}

	w2 := httptest.NewRecorder()
	s.handleWebhookDeliveryRetry(w2, httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/wh-1/deliveries/d-9/retry", nil), "wh-1", "d-9")
	if w2.Code != http.StatusNotImplemented {
		t.Errorf("delivery-retry: want 501, got %d body=%s", w2.Code, w2.Body.String())
	}
	if body := w2.Body.String(); strings.Contains(body, "retrying") {
		t.Errorf("delivery-retry: fabricated retrying confirmation leaked: %s", body)
	}
}
