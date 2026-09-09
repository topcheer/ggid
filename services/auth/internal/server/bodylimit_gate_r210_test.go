package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#407 R210) the readJSONBody helper chain now enforces the package-wide
// 1MB cap: an oversized body must fail decode (previously read unbounded
// into memory before any parse).
func TestReadJSONBodyLimit(t *testing.T) {
	var v map[string]any
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/x",
		strings.NewReader(`{"pad":"`+strings.Repeat("a", 2<<20)+`"}`))
	err := readJSONBody(rr, req, &v)
	if err == nil {
		t.Fatalf("2MB body must fail the 1MB cap (#407)")
	}
}

// (#409 R210) password-history config write arms are admin-gated: the gate
// fires before the body decode for non-admins; admins reach the decode.
func TestPasswordHistoryConfigAdminGate(t *testing.T) {
	h := &Handler{}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/password-history/config",
		strings.NewReader(`{"history_count":1}`))
	rr := httptest.NewRecorder()
	h.handlePasswordHistoryConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("config PUT without admin scope: got %d want 403 (#409)", rr.Code)
	}

	// (#458 R248) the store is a single global config - tenant:admin
	// changing it for EVERY tenant is now platform-only.
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handlePasswordHistoryConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin config PUT must be 403 (global store), got %d (#458)", rr.Code)
	}
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	h.handlePasswordHistoryConfig(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("platform config PUT should apply: got %d body=%s", rr.Code, rr.Body.String())
	}
}

// (#458 R248 sa-138) the GET arm must be admin-gated too (policy posture
// disclosure), mirroring the DLP list arm.
func TestPasswordHistoryConfigGETGated(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password-history/config", nil)
	rr := httptest.NewRecorder()
	h.handlePasswordHistoryConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("config GET without admin scope: got %d want 403 (#458)", rr.Code)
	}
}
