package server

// (#789 M3 R33 companion) the standard chain once shipped unwired (srv.Handler
// kept the bare mux while the chain was built beside it). Pin the wiring.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBuildHandler_StandardChainLive(t *testing.T) {
	s := &Server{}
	probe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := s.buildHandler(probe)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rr.Code)
	}
	// RequestID middleware must set a request ID header on the way out.
	if rr.Header().Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID header not set - RequestID not in the chain")
	}
	// SecurityHeaders middleware must set at least one security header.
	if rr.Header().Get("X-Content-Type-Options") == "" {
		t.Fatal("X-Content-Type-Options not set - SecurityHeaders not in the chain")
	}
}
