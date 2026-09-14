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

// (#633 R46) the console erase-my-data flow sends type=erasure - the #626
// enum must accept it (deletion alias) or every erase click 400s.
func TestDSR_ErasureAliasAccepted(t *testing.T) {
	s := &HTTPServer{}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/dsr/requests",
		strings.NewReader(`{"type":"erasure","user_id":"11111111-1111-1111-1111-111111111111"}`))
	s.handleDSR(rr, req)
	if rr.Code == http.StatusBadRequest {
		t.Fatalf("erasure must be accepted (console spelling), got 400: %s", rr.Body.String())
	}
}
