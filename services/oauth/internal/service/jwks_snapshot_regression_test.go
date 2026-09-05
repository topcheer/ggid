package service

import (
	stdcrypto "crypto"
	"crypto/rand"
	"crypto/rsa"
	"testing"
	"time"
)

// (#329 R143) GetJWKS must publish a keyset assembled from a SINGLE-lock
// snapshot: the old four independent locked reads could interleave with
// RotateKey and emit a torn keyset - [K0, K0] with the new kid missing, or
// the old kid dropped while its tokens still circulated - which verifiers
// cache for a full refresh TTL (platform-wide validation outage).
func TestJWKSSnapshot_AtomicUnderConcurrentRotation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	rkp := NewRotatingKeyProvider(key, 24*time.Hour)

	// Prime the grace window so previous != nil.
	if err := rkp.RotateKey(); err != nil {
		t.Fatalf("initial rotate: %v", err)
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = rkp.RotateKey()
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		curPub, curKid, prevPub, prevKid := rkp.JWKSSnapshot()
		if curPub == nil || curKid == "" {
			t.Fatal("snapshot missing current key")
		}
		if prevPub != nil && prevKid == "" {
			t.Fatal("snapshot with previous key but empty previous kid")
		}
		// The invariant the old torn read broke: current and previous
		// kids must never be equal, and both must be internally
		// consistent (same generation).
		if prevKid != "" && prevKid == curKid {
			t.Fatalf("torn snapshot: previous kid == current kid (%s)", curKid)
		}
		// Consistency with the live accessors taken together is the
		// caller's guarantee: the snapshot must always yield at least
		// the CURRENT signing kid.
		_ = stdcrypto.PublicKey(curPub) // type sanity: curPub is a public key
	}
	close(stop)
	<-done
}
