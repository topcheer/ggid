package middleware

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#443 R232) the gateway's hottest error paths must speak the #442 canonical
// nested envelope, not private dialects.
func TestWriteUnauthorized_CanonicalEnvelope(t *testing.T) {
	rr := httptest.NewRecorder()
	// (#460 R255) helper now takes r (delegates to WriteError for request_id).
	writeUnauthorized(rr, httptest.NewRequest("GET", "/", nil), "invalid or expired token")
	if rr.Code != 401 {
		t.Fatalf("status = %d", rr.Code)
	}
	if rr.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("WWW-Authenticate header must be preserved")
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error.Code != "unauthenticated" {
		t.Fatalf("code = %q want unauthenticated", body.Error.Code)
	}
	if strings.Contains(rr.Body.String(), "\"type\"") {
		t.Fatal("RFC7807 dialect must be gone")
	}
}
