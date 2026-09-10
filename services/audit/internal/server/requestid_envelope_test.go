package httpserver

// (#460 R262) audit error envelopes carry request_id from the gateway
// X-Request-ID header (writeJSONErrorR); the plain helper omits it.
import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
