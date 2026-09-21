package middleware

// (#1012 R83) WriteErrorWithRequest id-source pins: the function used to
// read the RAW X-Request-ID request header first - but the mounted RequestID
// middleware only writes the response header + ctx (never r.Header), so a
// client that sent no id (curl default) made every 400/415 from
// ContentTypeValidator mint a fresh UUID that matched nothing in the logs,
// and the header Set overwrote the chain id the middleware had already
// placed on the response. The fix is ctx-first (the #640 R48 WriteError
// canon), header as fallback.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r1012Write(w *httptest.ResponseRecorder, req *http.Request) {
	WriteErrorWithRequest(w, req, http.StatusUnsupportedMediaType, "invalid_content_type", "unsupported content type")
}

// ctx-first: the chain id in ctx must win over ANY header value the client
// sent (or none) - body, response header and access logs then share one id.
func TestWriteErrorWithRequest_CtxIDWins_R1012(t *testing.T) {
	ctx := context.WithValue(context.Background(), RequestIDKey, "chain-id-123")
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", nil)
	req.Header.Set("X-Request-ID", "client-sent-999") // client-forged/different
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	r1012Write(w, req)

	if got := w.Header().Get("X-Request-ID"); got != "chain-id-123" {
		t.Fatalf("ctx chain id must win, response header got %q", got)
	}
	if !strings.Contains(w.Body.String(), "chain-id-123") {
		t.Fatalf("body must carry the chain id, got %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "client-sent-999") {
		t.Fatalf("client header id must not leak into the error body")
	}
}

// Header fallback: no id in ctx -> the client's X-Request-ID is honored
// (preserves the old correlating behavior when the middleware was skipped).
func TestWriteErrorWithRequest_HeaderFallback_R1012(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	req.Header.Set("X-Request-ID", "header-id-999")

	w := httptest.NewRecorder()
	r1012Write(w, req)

	if got := w.Header().Get("X-Request-ID"); got != "header-id-999" {
		t.Fatalf("header id must be the fallback, got %q", got)
	}
}

// Neither source: a fresh non-empty id is minted (never an empty string).
func TestWriteErrorWithRequest_NoIDMints_R1012(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/x", nil)

	w := httptest.NewRecorder()
	r1012Write(w, req)

	id := w.Header().Get("X-Request-ID")
	if id == "" {
		t.Fatal("a fresh id must be minted when ctx and header are empty")
	}
	if !strings.Contains(w.Body.String(), id) {
		t.Fatalf("body must match the minted header id %q, got %s", id, w.Body.String())
	}
}
