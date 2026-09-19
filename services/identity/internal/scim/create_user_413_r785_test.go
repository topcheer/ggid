package scim

// (#785 family / R43) Regression: SCIM createUser swallowed the
// MaxBytesReader error and fell through to Unmarshal on truncated bytes -
// the caller got a misleading 400 "invalid syntax" instead of the 413
// signal. Mirrors the bulk endpoint's 413 shape (handler.go:678).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateUser_BodyTooLarge413_R785(t *testing.T) {
	h := &Handler{svc: nil} // returns before any service call
	// 10MB cap + 1 byte of padding forces the MaxBytesReader error.
	pad := strings.Repeat("x", 10<<20)
	body := `{"schemas":[],"userName":"u","pad":"` + pad + `"}`
	req := httptest.NewRequest(http.MethodPost, "/scim/v2/Users", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	h.createUser(context.Background(), w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("want 413, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "too large") {
		t.Fatalf("want too-large message, got %s", w.Body.String())
	}
}
