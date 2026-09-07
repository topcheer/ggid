package middleware

import (
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// (#R202) the 504 path and WriteHeader must serialize on the same mutex.
// Pre-fix shape: timeout branch read headerSet UNLOCKED after releasing mu -
// a concurrent WriteHeader could interleave, double-writing the status on
// the real writer (-race instant). The locked check-and-emit (writeTimeout)
// must fire the 504 exactly once and never after a handler status.
func TestTimeoutWriterWriteTimeoutSerialized(t *testing.T) {
	tw := &timeoutResponseWriter{ResponseWriter: httptest.NewRecorder()}

	// Handler already committed a status: writeTimeout must be a no-op.
	tw.WriteHeader(200)
	tw.writeTimeout(3 * time.Second)
	rec := tw.ResponseWriter.(*httptest.ResponseRecorder)
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("writeTimeout after handler status must not write, got code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Fresh writer: writeTimeout fires exactly once even when hammered.
	tw2 := &timeoutResponseWriter{ResponseWriter: httptest.NewRecorder()}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); tw2.WriteHeader(200) }()
	go func() { defer wg.Done(); tw2.writeTimeout(3 * time.Second) }()
	wg.Wait()
	rec2 := tw2.ResponseWriter.(*httptest.ResponseRecorder)
	// Exactly one of {200, 504+body} may land - never both statuses, and
	// the 504 body never rides on a 200 (that would be the pre-fix
	// interleaving).
	if rec2.Code == 504 && rec2.Body.Len() == 0 {
		t.Fatal("504 fired without its body")
	}
	if rec2.Code == 200 && rec2.Body.Len() != 0 {
		t.Fatalf("handler 200 got timeout body appended: %q", rec2.Body.String())
	}
}
