package httpserver

// (#846 R56) dsr_requests converged on the 018_data_governance shape
// (id UUID PK, user_id UUID): on the main deployment track 018 lands
// before 024's IF-NOT-EXISTS TEXT block, so the table has ALWAYS been
// UUID-shaped there - the old "dsr-" prefixed TEXT ids 22P02'd on every
// INSERT (GDPR Art.15-21 create path dead). The handler now mints a UUID
// id and validates user_id as UUID up front. These pin the contract on
// the nil-pool branch (id generation happens before the pool branch).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDSRCreate_UUIDIDContract_R846(t *testing.T) {
	s := &HTTPServer{}
	user := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/dsr",
		strings.NewReader(`{"type":"access","user_id":"`+user.String()+`"}`))
	rr := httptest.NewRecorder()
	s.handleDSR(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("valid DSR create must 201, got %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	// id must be a bare UUID (parses), not the legacy "dsr-" prefix.
	i := strings.Index(body, `"id":"`)
	if i < 0 {
		t.Fatalf("no id in response: %s", body)
	}
	idStr := body[i+6:]
	idStr = idStr[:strings.IndexByte(idStr, '"')]
	if strings.HasPrefix(idStr, "dsr-") {
		t.Fatalf("legacy TEXT id prefix must be gone, got %q", idStr)
	}
	if _, err := uuid.Parse(idStr); err != nil {
		t.Fatalf("id must be UUID-parseable (018 shape column), got %q: %v", idStr, err)
	}
}

func TestDSRCreate_NonUUIDUserIDRejected_R846(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/dsr",
		strings.NewReader(`{"type":"access","user_id":"alice@example.com"}`))
	rr := httptest.NewRecorder()
	s.handleDSR(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("non-UUID user_id must 400 (UUID column contract), got %d: %s", rr.Code, rr.Body.String())
	}
}
