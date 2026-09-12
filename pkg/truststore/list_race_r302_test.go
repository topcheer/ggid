package truststore

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// (#519 R302) ListCertificates/GetCertificate used to write DaysToExpiry on
// the shared *Certificate while holding only mu2.RLock - RWMutex read locks
// do not exclude each other, so two concurrent readers raced on the same
// field (live HTTP callers: auth trust_store_handler list + get paths).
// Run with -race: the old code flags "WARNING: DATA RACE"; the copy-based
// fix must stay clean.
func TestListCertificates_ConcurrentNoRace_R302(t *testing.T) {
	s := &MemoryStore{cert: map[string]*Certificate{}}
	for i := 0; i < 8; i++ {
		s.cert[fmt.Sprintf("cert-%d", i)] = &Certificate{
			ID: fmt.Sprintf("cert-%d", i), ExpiryDate: time.Now().Add(72 * time.Hour),
		}
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				for _, c := range s.ListCertificates() {
					if c.DaysToExpiry < 0 || c.DaysToExpiry > 3 {
						t.Errorf("cert %s: implausible DaysToExpiry %d (#519 R302)", c.ID, c.DaysToExpiry)
					}
				}
				id := fmt.Sprintf("cert-%d", g%8)
				if c, err := s.GetCertificate(id); err == nil && (c.DaysToExpiry < 0 || c.DaysToExpiry > 3) {
					t.Errorf("get %s: implausible DaysToExpiry %d (#519 R302)", id, c.DaysToExpiry)
				}
			}
		}(g)
	}
	wg.Wait()
}

// (#519 R302) read paths must not mutate shared state: the returned
// certificate is a copy, not the stored pointer.
func TestGetCertificate_ReturnsCopyNotShared_R302(t *testing.T) {
	s := &MemoryStore{cert: map[string]*Certificate{
		"a": {ID: "a", ExpiryDate: time.Now().Add(48 * time.Hour)},
	}}
	got, err := s.GetCertificate("a")
	if err != nil {
		t.Fatal(err)
	}
	got.DaysToExpiry = 999 // mutate the returned copy
	if s.cert["a"].DaysToExpiry == 999 {
		t.Fatalf("GetCertificate returned the shared pointer - mutating it changed the store (#519 R302)")
	}
	if c, _ := s.GetCertificate("a"); c.DaysToExpiry == 999 {
		t.Fatalf("store state leaked between reads (#519 R302)")
	}
}
