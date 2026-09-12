package httpserver

// (#460 R262) audit error envelopes carry request_id from the gateway
// X-Request-ID header (writeJSONErrorR); the plain helper omits it.
import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestWriteJSONErrorR_CarriesRequestID(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/audit/events", nil)
	r.Header.Set("X-Request-ID", "req-abc-123")
	writeJSONErrorR(w, r, http.StatusBadRequest, "boom")

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d", w.Code)
	}
	var env struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if env.Error.RequestID != "req-abc-123" {
		t.Fatalf("request_id not carried: %q", env.Error.RequestID)
	}
	if env.Error.Code != "invalid_argument" {
		t.Fatalf("code: %q", env.Error.Code)
	}
}

func TestWriteJSONErrorR_OmitsWhenAbsent(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	writeJSONErrorR(w, r, http.StatusInternalServerError, "x")
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	errObj := env["error"].(map[string]any)
	if _, present := errObj["request_id"]; present {
		t.Fatalf("request_id must be omitted when header absent, got %v", errObj["request_id"])
	}
}

// (#554 E5 R318) the raw header is clamped before entering the envelope:
// a control-char id is replaced by a regenerated UUID instead of echoed.
func TestWriteJSONErrorR_ClampsRawRequestID_R318(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/audit/events", nil)
	r.Header.Set("X-Request-ID", "bad\x01id\n")
	writeJSONErrorR(w, r, http.StatusBadRequest, "boom")
	body := w.Body.String()
	if strings.Contains(body, "bad\\x01") || strings.Contains(body, "bad\\n") {
		t.Fatalf("raw crafted id echoed into envelope (#554 E5 R318): %s", body)
	}
	if !strings.Contains(body, "req-") && !regexp.MustCompile(`"request_id":"[0-9a-f-]{36}"`).MatchString(body) {
		t.Fatalf("expected a regenerated UUID request_id in envelope (#554 E5 R318): %s", body)
	}
}
