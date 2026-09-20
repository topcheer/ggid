package httpserver

// (#812 family R65) pin: jitCreateRequest's uuid-parse 400s must use the
// structured writeJSONError envelope like every other 400 in the same
// function - the old inline map[string]string{"error": ...} flipped the
// error-body shape within one endpoint (flat string vs {code,message}).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestJITCreate_ValidationUsesStructuredEnvelope_R65(t *testing.T) {
	s := &HTTPServer{}
	tid := uuid.New()

	cases := []struct {
		name string
		body string
	}{
		{"bad user_id", `{"user_id":"not-a-uuid","role_id":"` + uuid.NewString() + `","reason":"x"}`},
		{"bad role_id", `{"user_id":"` + uuid.NewString() + `","role_id":"not-a-uuid","reason":"x"}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/jit/requests", strings.NewReader(tc.body))
		req.Header.Set("X-Tenant-ID", tid.String())
		w := httptest.NewRecorder()
		s.jitCreateRequest(w, req)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", tc.name, w.Code, w.Body.String())
		}
		body := w.Body.String()
		// Structured envelope: {"error":{"code":...,"message":...}} - the
		// flat form would serialize as {"error":"valid user_id is required"}
		// with no nested object.
		if !strings.Contains(body, `"code"`) || !strings.Contains(body, `"message"`) {
			t.Fatalf("%s: expected structured {code,message} envelope, got %s", tc.name, body)
		}
	}
}
