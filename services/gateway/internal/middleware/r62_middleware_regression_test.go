package middleware

// (#154/#155 R62) Regressions: InputValidation must read every JSON body
// through a size cap (chunked ContentLength=-1 used to reach an unbounded
// io.ReadAll pre-auth; an exactly-at-limit body used to skip the scan
// entirely), and TimeoutMiddleware must forward handler panics to the outer
// recovery middleware instead of returning an implicit empty 200.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInputValidation_ChunkedBodyScannedAndCapped(t *testing.T) {
	orig := defaultValidationConfig
	SetInputValidationConfig(InputValidationConfig{
		Enabled:     true,
		MaxBodySize: 256,
		ExemptPaths: map[string]bool{},
	})
	defer SetInputValidationConfig(orig)

	var sawBody string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		sawBody = string(buf[:n])
		w.WriteHeader(http.StatusOK)
	})
	h := InputValidationMiddleware(next)

	// Chunked-style: ContentLength unknown (-1). Used to hit io.ReadAll
	// with NO cap; now the read is bounded by MaxBytesReader and the
	// content is still scanned.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(`{"a":"' or 1=1 --"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1 // simulate chunked
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("chunked malicious body must be rejected: got %d want 400 (#154): %s", rr.Code, rr.Body.String())
	}

	// Oversized chunked body: 413, never an unbounded buffer.
	big := `{"pad":"` + strings.Repeat("A", 4096) + `"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(big))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunked body: got %d want 413 (#154)", rr.Code)
	}

	// Clean chunked body passes through and is restored for downstream.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/x", strings.NewReader(`{"ok":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("clean chunked body: got %d want 200 (#154): %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(sawBody, `"ok"`) {
		t.Fatalf("downstream must see restored body (#154): %q", sawBody)
	}
}

func TestInputValidation_ExactlyAtLimitStillScanned(t *testing.T) {
	// (#154 A2) a body with ContentLength exactly == MaxBodySize used to
	// skip the scan entirely (both the < gate and the inner > check fell
	// through). It must now be scanned.
	orig := defaultValidationConfig
	SetInputValidationConfig(InputValidationConfig{
		Enabled:     true,
		MaxBodySize: 4096,
		ExemptPaths: map[string]bool{},
	})
	defer SetInputValidationConfig(orig)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := InputValidationMiddleware(next)

	// Build a body whose length equals MaxBodySize with a signature inside.
	payload := `' or 1=1 --`
	maxSize := int(defaultValidationConfig.MaxBodySize)
	base := len(`{"q":"`) + len(payload) + len(`"`) + len(`}`)
	pad := bytes.Repeat([]byte(" "), maxSize-base)
	body := append([]byte(`{"q":"`+payload+`"`), append(pad, []byte(`}`)...)...)
	if len(body) != maxSize {
		t.Fatalf("fixture: body len %d != %d", len(body), maxSize)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/x", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("at-limit malicious body must be scanned and rejected: got %d (#154)", rr.Code)
	}
}

func TestTimeoutMiddleware_PanicForwardsToOuterRecovery(t *testing.T) {
	// (#155) a panicking handler behind TimeoutMiddleware used to yield an
	// implicit empty 200; the panic must reach an OUTER recover so a proper
	// 500 envelope is written.
	cfg := &TimeoutConfig{Default: 5 * time.Second}
	panicky := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom-r62")
	})
	timed := TimeoutMiddleware(cfg)(panicky)
	// emulate the router's PanicRecovery outside layer
	recovered := 0
	outer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				recovered++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte(`{"error":"internal server error"}`))
			}
		}()
		timed.ServeHTTP(w, r)
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/users/123", nil)
	rr := httptest.NewRecorder()
	outer.ServeHTTP(rr, req)
	if recovered != 1 {
		t.Fatalf("panic must propagate to outer recovery exactly once: recovered=%d (#155)", recovered)
	}
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("panic response: got %d want 500 (#155) - implicit 200 regression", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "internal server error") {
		t.Fatalf("panic response must carry the error envelope (#155): %s", rr.Body.String())
	}
}
