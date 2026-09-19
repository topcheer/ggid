package authprovider

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	gerr "github.com/ggid/ggid/pkg/errors"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

// TestTransparentRehash verifies that when a legacy bcrypt hash is verified
// successfully, the rehash callback is invoked asynchronously.
func TestTransparentRehash(t *testing.T) {
	pw := "testpw-rehash-1"
	bcryptHash, _ := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)

	var rehashCalled int32
	var capturedUserID atomic.Value // stores uuid.UUID

	store := &mockCredentialStore{
		credential: &LocalCredential{
			UserID:       uuid.New(),
			Username:     "rehash-test-user",
			Status:       "active",
			PasswordHash: string(bcryptHash),
		},
	}

	provider := NewLocalProvider(store)
	provider.SetRehashCallback(func(ctx context.Context, userID uuid.UUID, plainPw, oldHash string) {
		capturedUserID.Store(userID)
		atomic.StoreInt32(&rehashCalled, 1)
		// Generate new Argon2id hash (simulating DB update).
		_, _ = crypto.HashPassword(plainPw)
	})

	_, err := provider.Authenticate(localCtx(t), Credentials{
		Username: "rehash-test-user",
		Password: pw,
	})
	if err != nil {
		t.Fatalf("authentication failed: %v", err)
	}

	// The rehash callback runs asynchronously; wait for it.
	for i := 0; i < 200; i++ {
		if atomic.LoadInt32(&rehashCalled) == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	if atomic.LoadInt32(&rehashCalled) != 1 {
		t.Error("rehash callback was not invoked for legacy bcrypt hash")
	}
	if capturedUserID.Load() == nil {
		t.Fatal("capturedUserID was never stored")
	}
	if capturedUserID.Load().(uuid.UUID) != store.credential.UserID {
		t.Error("rehash callback received wrong user ID")
	}
}

// TestCorruptedHashReturnsErrInternal verifies that a corrupted/unrecognized
// hash format returns ErrInternal (not ErrUnauthenticated).
func TestCorruptedHashReturnsErrInternal(t *testing.T) {
	store := &mockCredentialStore{
		credential: &LocalCredential{
			UserID:       uuid.New(),
			Username:     "corrupt-user",
			Status:       "active",
			PasswordHash: "totally-corrupted-hash-string",
		},
	}

	provider := NewLocalProvider(store)
	_, err := provider.Authenticate(localCtx(t), Credentials{
		Username: "corrupt-user",
		Password: "somepw",
	})
	if err == nil {
		t.Fatal("expected error for corrupted hash")
	}

	ge, ok := gerr.AsGGIDError(err)
	if !ok {
		t.Fatalf("expected GGIDError, got %T: %v", err, err)
	}
	if ge.Code != gerr.ErrInternal {
		t.Errorf("expected ErrInternal for corrupted hash, got %s", ge.Code)
	}
}

// TestRehashCtxSurvivesRequestCancellation (#897 R32) verifies that the
// rehash goroutine detaches from the request lifecycle: net/http cancels
// r.Context() the moment the login handler returns, which raced the async
// DB write into "context canceled". The callback ctx must stay usable
// after the request ctx is canceled.
func TestRehashCtxSurvivesRequestCancellation(t *testing.T) {
	pw := "testpw-rehash-cancel"
	bcryptHash, _ := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)

	store := &mockCredentialStore{
		credential: &LocalCredential{
			UserID:       uuid.New(),
			Username:     "rehash-cancel-user",
			Status:       "active",
			PasswordHash: string(bcryptHash),
		},
	}

	ctx, cancel := context.WithCancel(localCtx(t))
	defer cancel()

	var cbCtxErr error
	done := make(chan struct{})
	provider := NewLocalProvider(store)
	provider.SetRehashCallback(func(cbCtx context.Context, _ uuid.UUID, _, _ string) {
		defer close(done)
		// Simulate the login handler returning (and net/http canceling
		// the request ctx) while the rehash work is still in flight.
		cancel()
		select {
		case <-cbCtx.Done():
			cbCtxErr = cbCtx.Err()
		case <-time.After(100 * time.Millisecond):
			cbCtxErr = nil // still alive: detached from the request ctx
		}
	})

	if _, err := provider.Authenticate(ctx, Credentials{
		Username: "rehash-cancel-user",
		Password: pw,
	}); err != nil {
		t.Fatalf("authentication failed: %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("rehash callback was not invoked")
	}
	if cbCtxErr != nil {
		t.Errorf("rehash ctx must survive request cancellation, got: %v", cbCtxErr)
	}
}

// TestArgon2idNoRehash verifies that Argon2id hashes do NOT trigger rehash.
func TestArgon2idNoRehash(t *testing.T) {
	pw := "testpw-argon-norehash"
	argonHash, _ := crypto.HashPassword(pw)

	var rehashCalled int32
	store := &mockCredentialStore{
		credential: &LocalCredential{
			UserID:       uuid.New(),
			Username:     "argon-user",
			Status:       "active",
			PasswordHash: argonHash,
		},
	}

	provider := NewLocalProvider(store)
	provider.SetRehashCallback(func(ctx context.Context, userID uuid.UUID, plainPw, oldHash string) {
		atomic.StoreInt32(&rehashCalled, 1)
	})

	_, err := provider.Authenticate(localCtx(t), Credentials{
		Username: "argon-user",
		Password: pw,
	})
	if err != nil {
		t.Fatalf("authentication failed: %v", err)
	}

	// Give goroutine time to run (it shouldn't).
	for i := 0; i < 50; i++ {
		if atomic.LoadInt32(&rehashCalled) != 0 {
			break
		}
	}

	if atomic.LoadInt32(&rehashCalled) != 0 {
		t.Error("rehash callback should NOT be invoked for Argon2id hash")
	}
}
