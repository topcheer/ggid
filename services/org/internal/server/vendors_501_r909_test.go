package httpserver

// (#909 R42) Regression: GET /api/v1/org/vendors previously returned a
// hardcoded five-vendor ledger (AWS/Datadog/Stripe/Slack/ZoomInfo) with
// fabricated SOC2/PCI compliance states. No vendor store exists - the
// endpoint must answer honest 501, never fiction.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVendors_Honest501_R909(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/org/vendors", nil)
	w := httptest.NewRecorder()
	s.handleVendors(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501, got %d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "not implemented") || !strings.Contains(body, "vendor") {
		t.Fatalf("expected honest not-implemented message, got %q", body)
	}
	// The fabricated ledger must be gone.
	for _, ghost := range []string{"AWS", "Datadog", "ZoomInfo", "SOC2"} {
		if strings.Contains(body, ghost) {
			t.Errorf("fabricated vendor data leaked: %q in %q", ghost, body)
		}
	}
}
