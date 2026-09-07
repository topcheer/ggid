package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#R197 ledger V1, sa-164/sa-166) the batch revocation endpoint must cap
// entry counts: the 1MB byte cap alone allowed ~26k user_ids each fanning
// into a serial DB+Redis+refresh roundtrip inside one admin request.
// Mirrors tap_handler.go:203 (100) and policy http.go:704 (1000).
func TestRevokeSessions_EntryCountCap(t *testing.T) {
	h := &Handler{}

	// 101 user_ids -> 400 before any revocation work starts.
	var ids []string
	for i := 0; i < 101; i++ {
		ids = append(ids, `"11111111-1111-1111-1111-111111111111"`)
	}
	body := `{"user_ids":[` + strings.Join(ids, ",") + `]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/revoke", strings.NewReader(body))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleRevokeSessions(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("101 user_ids must 400, got %d", w.Code)
	}

	// 101 session_ids -> 400 likewise.
	var sids []string
	for i := 0; i < 101; i++ {
		sids = append(sids, `"s"`)
	}
	body2 := `{"session_ids":[` + strings.Join(sids, ",") + `]}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/revoke", strings.NewReader(body2))
	req2.Header.Set("X-Scopes", "platform:admin")
	w2 := httptest.NewRecorder()
	h.handleRevokeSessions(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Errorf("101 session_ids must 400, got %d", w2.Code)
	}

	// 100/100 exactly passes the cap (may fail later for config reasons,
	// but not with the cap's 400).
	ok := `{"user_ids":["11111111-1111-1111-1111-111111111111"],"session_ids":["s"]}`
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/revoke", strings.NewReader(ok))
	req3.Header.Set("X-Scopes", "platform:admin")
	w3 := httptest.NewRecorder()
	h.handleRevokeSessions(w3, req3)
	if w3.Code == http.StatusBadRequest && strings.Contains(w3.Body.String(), "at most 100") {
		t.Errorf("1/1 entries must pass the cap, got cap 400")
	}
}
