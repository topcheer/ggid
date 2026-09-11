package service

import (
	stdcrypto "crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
)

// RotatingKeyProvider implements pkg/crypto.KeyProvider with support for graceful
// key rotation. The old key remains valid for a configurable grace period
// after a new key is generated, allowing in-flight tokens to be verified.
type RotatingKeyProvider struct {
	mu          sync.RWMutex
	current     *rsa.PrivateKey
	currentID   string
	previous    *rsa.PrivateKey
	previousID  string
	rotatedAt   time.Time
	createdAt   time.Time
	gracePeriod time.Duration
}

// NewRotatingKeyProvider creates a new key provider with an initial key.
func NewRotatingKeyProvider(initialKey *rsa.PrivateKey, gracePeriod time.Duration) *RotatingKeyProvider {
	if gracePeriod == 0 {
		gracePeriod = 24 * time.Hour
	}
	now := time.Now()
	return &RotatingKeyProvider{
		current:     initialKey,
		currentID:   generateKeyID(initialKey),
		createdAt:   now,
		rotatedAt:   now, // initialize so KeyAge works from startup
		gracePeriod: gracePeriod,
	}
}

// Public returns the current signing public key.
func (r *RotatingKeyProvider) Public() stdcrypto.PublicKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &r.current.PublicKey
}

// Signer returns the current signing private key as a crypto.Signer.
func (r *RotatingKeyProvider) Signer() stdcrypto.Signer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.current
}

// Metadata returns the current key identifier and algorithm.
func (r *RotatingKeyProvider) Metadata() crypto.KeyMetadata {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return crypto.KeyMetadata{
		KeyID:     r.currentID,
		Algorithm: crypto.RS256,
		Use:       "sig",
	}
}

// Close releases resources held by the provider.
func (r *RotatingKeyProvider) Close() error { return nil }

// PublicKey returns the current signing public key (backward-compatible helper).
func (r *RotatingKeyProvider) PublicKey() *rsa.PublicKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &r.current.PublicKey
}

// PrivateKey returns the current signing private key.
func (r *RotatingKeyProvider) PrivateKey() *rsa.PrivateKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.current
}

// KeyID returns the current key identifier.
func (r *RotatingKeyProvider) KeyID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.currentID
}

// RotateKey generates a new signing key and demotes the current key to
// "previous" status. The previous key remains available for JWT verification
// during the grace period.
func (r *RotatingKeyProvider) RotateKey() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate new signing key: %w", err)
	}

	// (#498 R286) the key ID is computed BEFORE any state mutation and all
	// four assignments happen contiguously - a panic between the demotion
	// and the promotion previously clobbered r.previous (grace-period key
	// lost while its tokens were still circulating) with no rollback.
	newID := generateKeyID(newKey)

	// Demote current to previous, then promote the new key.
	r.previous = r.current
	r.previousID = r.currentID
	r.rotatedAt = time.Now()
	r.current = newKey
	r.currentID = newID

	slog.Info("JWT signing key rotated",
		"new_kid", r.currentID,
		"previous_kid", r.previousID,
		"grace_period", r.gracePeriod.String(),
	)
	return nil
}

// PreviousPublicKey returns the previous key if within grace period, nil otherwise.
// Used for JWT verification of tokens signed before rotation.
func (r *RotatingKeyProvider) PreviousPublicKey() *rsa.PublicKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.previous == nil {
		return nil
	}
	if time.Since(r.rotatedAt) > r.gracePeriod {
		return nil
	}
	return &r.previous.PublicKey
}

// PreviousKeyID returns the previous key ID if within grace period.
func (r *RotatingKeyProvider) PreviousKeyID() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.previous == nil || time.Since(r.rotatedAt) > r.gracePeriod {
		return ""
	}
	return r.previousID
}

// JWKSSnapshot (#329 R143) returns the current and (grace-period)
// previous key material under a SINGLE RLock. GetJWKS previously read
// Metadata()/Public()/PreviousPublicKey()/PreviousKeyID() as four
// independent locked reads - a RotateKey interleaving between them
// produced a keyset of [K0, K0] (new kid missing) or dropped the old
// kid while its tokens still circulated; verifiers cached that broken
// keyset for a full refresh TTL.
func (r *RotatingKeyProvider) JWKSSnapshot() (cur *rsa.PublicKey, curKid string, prev *rsa.PublicKey, prevKid string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cur = &r.current.PublicKey
	curKid = r.currentID
	if r.previous != nil && time.Since(r.rotatedAt) <= r.gracePeriod {
		prev = &r.previous.PublicKey
		prevKid = r.previousID
	}
	return
}

// IsGracePeriodExpired returns true if the previous key has aged out.
func (r *RotatingKeyProvider) IsGracePeriodExpired() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.previous != nil && time.Since(r.rotatedAt) > r.gracePeriod
}

// CleanupExpired removes the previous key if the grace period has elapsed.
func (r *RotatingKeyProvider) CleanupExpired() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.previous != nil && time.Since(r.rotatedAt) > r.gracePeriod {
		slog.Info("JWT previous key grace period expired, removing", "kid", r.previousID)
		r.previous = nil
		r.previousID = ""
	}
}

// StartRotationTicker starts a background goroutine that rotates the key at
// the given interval. Returns a stop function.
func (r *RotatingKeyProvider) StartRotationTicker(interval time.Duration) func() {
	ticker := time.NewTicker(interval)
	done := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		// (#498 R286) recover moved INSIDE the loop: the top-level recover
		// let a single iteration panic kill the goroutine permanently -
		// rotation silently stopped forever (one error log, no more
		// rotations, no more cleanups) while the service kept running.
		for {
			select {
			case <-ticker.C:
				func() {
					defer func() {
						if rec := recover(); rec != nil {
							slog.Error("key rotation tick panicked (loop continues)", "error", rec)
						}
					}()
					if err := r.RotateKey(); err != nil {
						slog.Error("scheduled key rotation failed", "error", err)
					}
					r.CleanupExpired()
				}()
			case <-done:
				ticker.Stop()
				return
			}
		}
	}()
	return func() { stopOnce.Do(func() { close(done) }) }
}

// RotatedAt returns when the key was last rotated.
func (r *RotatingKeyProvider) RotatedAt() time.Time {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.rotatedAt
}

// KeyAge returns how long the current key has been in use.
func (r *RotatingKeyProvider) KeyAge() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return time.Since(r.rotatedAt)
}

// StartAutoRotation starts a background goroutine that checks key age every
// checkInterval and rotates the key if it exceeds maxAge. An optional auditFn
// is called after each successful rotation (e.g., to publish an audit event).
// Returns a stop function.
func (r *RotatingKeyProvider) StartAutoRotation(checkInterval, maxAge time.Duration, auditFn func(oldKid, newKid string)) func() {
	if checkInterval <= 0 {
		checkInterval = 1 * time.Hour
	}
	if maxAge <= 0 {
		maxAge = 90 * 24 * time.Hour // default: 90 days
	}
	ticker := time.NewTicker(checkInterval)
	done := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		// (#498 R286) same as the scheduled ticker: per-iteration recover.
		for {
			select {
			case <-ticker.C:
				func() {
					defer func() {
						if rec := recover(); rec != nil {
							slog.Error("auto key rotation tick panicked (loop continues)", "error", rec)
						}
					}()
					r.autoRotateTick(maxAge, auditFn)
				}()
			case <-done:
				ticker.Stop()
				return
			}
		}
	}()
	return func() { stopOnce.Do(func() { close(done) }) }
}

// autoRotateTick is one iteration of the auto-rotation loop, extracted so
// the per-iteration recover in StartAutoRotation guards exactly this body.
func (r *RotatingKeyProvider) autoRotateTick(maxAge time.Duration, auditFn func(old, new string)) {
	age := r.KeyAge()
	if age > maxAge {
		oldKid := r.KeyID()
		if err := r.RotateKey(); err != nil {
			slog.Error("auto key rotation failed", "error", err, "key_age", age.String())
			return
		}
		newKid := r.KeyID()
		slog.Info("auto key rotation completed",
			"old_kid", oldKid, "new_kid", newKid,
			"key_age", age.String(), "max_age", maxAge.String())
		if auditFn != nil {
			auditFn(oldKid, newKid)
		}
	}
	r.CleanupExpired()
}

// ResolveKeyByID returns the private key matching the given kid, checking both
// current and previous (within grace period).
func (r *RotatingKeyProvider) ResolveKeyByID(kid string) *rsa.PrivateKey {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if kid == r.currentID {
		return r.current
	}
	if kid == r.previousID && time.Since(r.rotatedAt) <= r.gracePeriod {
		return r.previous
	}
	return nil
}

// generateKeyID derives a stable key ID from the public key using SHA256.
func generateKeyID(key *rsa.PrivateKey) string {
	pubBytes, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "fallback-kid"
	}
	h := sha256.Sum256(pubBytes)
	return hex.EncodeToString(h[:8])
}

// Compile-time interface check.
var _ crypto.KeyProvider = (*RotatingKeyProvider)(nil)
