package httpserver

// (#626 R43) DSR type is a closed regulatory set; correlation alert_action
// is a closed enforcement set. Free text must 400.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDSR_TypeEnum_Closed(t *testing.T) {
	s := &HTTPServer{}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/dsr/requests",
		strings.NewReader(`{"type":"exfiltrate-everything","user_id":"11111111-1111-1111-1111-111111111111"}`))
	s.handleDSR(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("bogus DSR type must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}
