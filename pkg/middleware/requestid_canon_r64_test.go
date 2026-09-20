package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (R64 sa-128) RequestID must propagate the minted id inward via the request
// header so nested RequestID wraps (handler-level pair under a server-level
// chain - auth/identity ServeHTTP under their main.go/server.go chains) reuse
// the same correlation key instead of minting a second one that left response
// header, inner logs and outer panic envelope disagreeing.
func TestRequestID_NestedReusesOuterID(t *testing.T) {
	var innerSeen, outerSeen string
	inner := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		innerSeen = FromContext(r.Context())
	}))
	outer := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outerSeen = FromContext(r.Context())
		inner.ServeHTTP(w, r)
	}))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil) // no client-supplied id
	outer.ServeHTTP(w, req)

	if outerSeen == "" {
		t.Fatal("outer RequestID did not mint an id")
	}
	if innerSeen != outerSeen {
		t.Fatalf("nested RequestID minted a second id: outer=%q inner=%q (split-brain correlation)", outerSeen, innerSeen)
	}
	if got := w.Header().Get("X-Request-ID"); got != outerSeen {
		t.Fatalf("response header id %q != minted id %q", got, outerSeen)
	}
}

// Client-supplied ids must keep round-tripping through nested wraps unchanged.
func TestRequestID_NestedPreservesClientID(t *testing.T) {
	var seen string
	h := RequestID(RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = FromContext(r.Context())
	})))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "client-trace-42")
	h.ServeHTTP(w, req)

	if seen != "client-trace-42" {
		t.Fatalf("client id not preserved through nesting: got %q", seen)
	}
}

// (R64 sa-128) The service assembly canon (gateway router.go:1038 precedent,
// adopted by 6 services this round): RequestID must wrap PanicRecovery so the
// recovered-panic 500 envelope carries the request id. With the old order
// (PanicRecovery outside RequestID) the envelope's request_id was always "".
func TestPanicRecovery_EnvelopeCarriesRequestID(t *testing.T) {
	panicky := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom-r64")
	})
	h := RequestID(PanicRecovery(panicky))

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/thing", nil) // no client id
	h.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	var env struct {
		Error     string `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
		t.Fatalf("envelope decode: %v", err)
	}
	minted := w.Header().Get("X-Request-ID")
	if minted == "" {
		t.Fatal("no request id minted")
	}
	if env.RequestID != minted {
		t.Fatalf("panic envelope request_id=%q, want minted %q (PanicRecovery read a context without the id)", env.RequestID, minted)
	}
}
