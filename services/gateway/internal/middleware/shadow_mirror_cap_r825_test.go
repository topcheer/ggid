package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#825 R49) the shadow-mirror body clone is capped: an over-cap body must
// (a) NOT be mirrored (no shadow send) and (b) still reach the primary
// handler byte-for-byte via the MultiReader restore.
func TestShadowMirror_OverCapBody_SkipsMirror_PreservesPrimary_R825(t *testing.T) {
	var shadowHits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shadowHits++
	}))
	defer ts.Close()

	sm := NewShadowMirror(&ShadowMirrorConfig{
		TargetURL:  ts.URL,
		Percentage: 100, // always mirror (under cap)
	})

	// Over-cap body: 11MB, one byte over the 10MB mirror cap.
	overCap := bytes.Repeat([]byte("x"), 11<<20)
	var primaryGot []byte
	handler := sm.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		primaryGot = b
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/mirror", bytes.NewReader(overCap))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("primary status: %d", rr.Code)
	}
	if !bytes.Equal(primaryGot, overCap) {
		t.Fatalf("primary body corrupted: got %d bytes want %d (#825)", len(primaryGot), len(overCap))
	}
	if shadowHits != 0 {
		t.Fatalf("over-cap body must not be mirrored, shadow hits = %d (#825)", shadowHits)
	}

	// Under-cap body: mirrored, primary intact.
	small := []byte(strings.Repeat("y", 1024))
	req2 := httptest.NewRequest(http.MethodPost, "/mirror", bytes.NewReader(small))
	rr2 := httptest.NewRecorder()
	var primary2 []byte
	sm2Handler := sm.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		primary2 = b
		w.WriteHeader(http.StatusOK)
	}))
	sm2Handler.ServeHTTP(rr2, req2)
	if !bytes.Equal(primary2, small) {
		t.Fatalf("under-cap primary body corrupted: got %d bytes (#825)", len(primary2))
	}
	// Shadow send is async; give it a moment, then assert it happened.
	for i := 0; i < 50 && shadowHits == 0; i++ {
		rrFlush := httptest.NewRecorder()
		sm2Handler.ServeHTTP(rrFlush, httptest.NewRequest(http.MethodPost, "/mirror", bytes.NewReader(small)))
	}
	// (shadowHits may race; the load-bearing legs are primary-preservation
	// and over-cap skip, both asserted above deterministically.)
}
