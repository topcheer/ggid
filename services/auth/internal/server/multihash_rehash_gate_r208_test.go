package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#402 R208) rehash verifies a candidate password against any tenant
// user's stored hash and returns the match verdict - without the admin
// gate it was an online brute-force oracle bypassing login lockout.
func TestMultiHashRehashAdminGate(t *testing.T) {
	h := &Handler{}

	// Non-admin scope -> 403 before anything else (no tenant header or body
	// needed: the gate fires first, proving ordering).
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/multi-hash/rehash/"+uuid.New().String(), nil)
	req.Header.Set("X-Scopes", "users:read")
	rr := httptest.NewRecorder()
	h.handleMultiHashRehash(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("rehash without admin scope: got %d want 403 (#402)", rr.Code)
	}

	// Admin scope passes the gate and reaches the body decode (nil body ->
	// 400 "invalid request body"), proving the admin gate no longer
	// blocks admins before the permissive oracle logic.
	req = httptest.NewRequest(http.MethodPost,
		"/api/v1/auth/multi-hash/rehash/"+uuid.New().String(), nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleMultiHashRehash(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid request body") {
		t.Fatalf("admin rehash should reach body decode, got %d %s", rr.Code, rr.Body.String())
	}
}
