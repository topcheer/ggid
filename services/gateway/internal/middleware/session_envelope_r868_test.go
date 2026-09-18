package middleware

// (#868 R67) the session endpoints' 10 error paths answered the flat
// {"error":"string"} shape while the same file declared the nested envelope
// canonical (#443 R232 fixed only the cookie leg). Pin the nested shape.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionErrorNestedEnvelope_R868(t *testing.T) {
	cases := []struct {
		status int
		code   string
	}{
		{http.StatusUnauthorized, "unauthenticated"},
		{http.StatusServiceUnavailable, "unavailable"},
		{http.StatusBadRequest, "invalid_argument"},
		{http.StatusNotFound, "not_found"},
		{http.StatusInternalServerError, "internal"},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		writeJSONError(w, tc.status, "boom")
		if w.Code != tc.status {
			t.Fatalf("status %d: got %d", tc.status, w.Code)
		}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("status %d: body not JSON: %v", tc.status, err)
		}
		if body.Error.Code != tc.code {
			t.Fatalf("status %d: code %q want %q", tc.status, body.Error.Code, tc.code)
		}
		if body.Error.Message != "boom" {
			t.Fatalf("status %d: message %q", tc.status, body.Error.Message)
		}
		// The flat shape must be gone: top-level "error" must be an object,
		// not the legacy bare string.
		var probe map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &probe)
		if _, isString := probe["error"].(string); isString {
			t.Fatalf("status %d: legacy flat error string still emitted", tc.status)
		}
	}
}
