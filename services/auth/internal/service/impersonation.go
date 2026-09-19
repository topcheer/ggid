package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"sync"

	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// ImpersonationToken represents a delegated admin token for impersonation.
type ImpersonationToken struct {
	TokenID        uuid.UUID `json:"token_id"`
	ImpersonatorID uuid.UUID `json:"impersonator_id"`
	TargetUserID   uuid.UUID `json:"target_user_id"`
	TenantID       uuid.UUID `json:"tenant_id"`
	Reason         string    `json:"reason"`
	IssuedAt       time.Time `json:"issued_at"`
	ExpiresAt      time.Time `json:"expires_at"`
	Revoked        bool      `json:"revoked"`
}

const (
	impersonationKeyPrefix = "ggid:imp_token:"
	// In-memory fallback when Redis is unavailable
)

var (
	impersonationMu    sync.RWMutex
	impersonationStore = make(map[uuid.UUID]*ImpersonationToken)
	impRedisClient     *redis.Client
)

// StartImpersonationCleanup starts a background goroutine that removes
// expired impersonation tokens from the in-memory store.
func StartImpersonationCleanup(ctx context.Context) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("impersonation cleanup panic: %v", r)
			}
		}()
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				// (#498 R286 pattern, sa-50 R44) per-iteration recover: a single
				// panicking cleanup permanently stopped token eviction (unbounded
				// in-memory growth) with only one error log.
				func() {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("impersonation cleanup tick panicked (loop continues): %v", r)
						}
					}()
					now := time.Now().UTC()
					impersonationMu.Lock()
					for id, t := range impersonationStore {
						if now.After(t.ExpiresAt) {
							delete(impersonationStore, id)
						}
					}
					expiryNotifMu.Lock()
					for uid, n := range expiryNotifs {
						if now.After(n.ExpiresAt) {
							delete(expiryNotifs, uid)
						}
					}
					for uid, ch := range expiryChannels {
						select {
						case <-ch:
						default:
							close(ch)
							delete(expiryChannels, uid)
						}
					}
					expiryNotifMu.Unlock()
					impersonationMu.Unlock()
				}()
			case <-ctx.Done():
				return
			}
		}
	}()
}

// SetImpersonationRedis injects a Redis client for persistent storage.
// When set, impersonation tokens survive process restarts.
func SetImpersonationRedis(rdb *redis.Client) {
	impersonationMu.Lock()
	impRedisClient = rdb
	impersonationMu.Unlock()
}

// IssueImpersonationToken creates a temporary token for admin to act as target user.
func IssueImpersonationToken(impersonatorID, targetUserID, tenantID uuid.UUID, reason string) (*ImpersonationToken, error) {
	if impersonatorID == uuid.Nil || targetUserID == uuid.Nil {
		return nil, fmt.Errorf("impersonator and target IDs required")
	}
	if impersonatorID == targetUserID {
		return nil, fmt.Errorf("cannot impersonate self")
	}
	if reason == "" {
		return nil, fmt.Errorf("reason is required for audit trail")
	}

	now := time.Now().UTC()
	t := &ImpersonationToken{
		TokenID:        uuid.New(),
		ImpersonatorID: impersonatorID,
		TargetUserID:   targetUserID,
		TenantID:       tenantID,
		Reason:         reason,
		IssuedAt:       now,
		ExpiresAt:      now.Add(15 * time.Minute),
	}

	impersonationMu.Lock()
	impersonationStore[t.TokenID] = t
	impersonationMu.Unlock()

	// Persist to Redis with TTL = expiry
	impersonationMu.RLock()
	redisClient := impRedisClient
	// (#487 R276) marshal a VALUE snapshot taken under the lock that
	// guards Revoked writes - marshaling the shared pointer raced a
	// concurrent Revoke (unsynchronized bool write vs read, -race bait).
	snap := *t
	impersonationMu.RUnlock()
	if redisClient != nil {
		data, mErr := json.Marshal(snap)
		if mErr != nil {
			return nil, fmt.Errorf("marshal impersonation token: %w", mErr)
		}
		ttl := time.Until(t.ExpiresAt)
		if ttl > 0 {
			// (#873 R70) a silent Set loss means downstream revocation lookups
			// miss this token - warn so the gap is observable. Bounded ctx so a
			// hung Redis cannot stall the impersonation grant.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := redisClient.Set(ctx, impersonationKeyPrefix+t.TokenID.String(), data, ttl); err != nil {
				slog.Warn("impersonation: redis persist failed", "token_id", t.TokenID, "error", err)
			}
			cancel()
		}
	}

	return t, nil
}

// GetImpersonationToken retrieves an impersonation token by ID.
func GetImpersonationToken(id uuid.UUID) (*ImpersonationToken, error) {
	// Try memory first
	impersonationMu.RLock()
	t, ok := impersonationStore[id]
	impersonationMu.RUnlock()
	if ok {
		return t, nil
	}
	// Try Redis (survives restart)
	impersonationMu.RLock()
	redisClient := impRedisClient
	impersonationMu.RUnlock()
	if redisClient != nil {
		data, err := redisClient.Get(context.Background(), impersonationKeyPrefix+id.String()).Bytes()
		if err == nil {
			var rt ImpersonationToken
			if json.Unmarshal(data, &rt) == nil {
				// Cache in memory
				impersonationMu.Lock()
				impersonationStore[id] = &rt
				impersonationMu.Unlock()
				return &rt, nil
			}
		}
	}
	return nil, fmt.Errorf("impersonation token not found")
}

// ValidateImpersonationToken checks if a token is valid (not revoked, not expired).
func ValidateImpersonationToken(id uuid.UUID) (*ImpersonationToken, error) {
	t, err := GetImpersonationToken(id)
	if err != nil {
		return nil, err
	}
	// (#141 R57) t.Revoked is written under impersonationMu in
	// RevokeImpersonationToken while GetImpersonationToken returned the
	// shared pointer unlocked - take the lock for the read.
	impersonationMu.RLock()
	revoked := t.Revoked
	impersonationMu.RUnlock()
	if revoked {
		return nil, fmt.Errorf("token revoked")
	}
	if time.Now().UTC().After(t.ExpiresAt) {
		return nil, fmt.Errorf("token expired")
	}
	return t, nil
}

// RevokeImpersonationToken revokes an active impersonation token.
func RevokeImpersonationToken(id uuid.UUID) error {
	t, err := GetImpersonationToken(id)
	if err != nil {
		return err
	}
	impersonationMu.Lock()
	t.Revoked = true
	impersonationMu.Unlock()
	// Update Redis
	impersonationMu.RLock()
	redisClient := impRedisClient
	// (#487 R276) marshal a VALUE snapshot taken under the lock that
	// guards Revoked writes - marshaling the shared pointer raced a
	// concurrent Revoke (unsynchronized bool write vs read, -race bait).
	snap := *t
	impersonationMu.RUnlock()
	if redisClient != nil {
		data, mErr := json.Marshal(snap)
		if mErr != nil {
			return fmt.Errorf("marshal impersonation token: %w", mErr)
		}
		ttl := time.Until(t.ExpiresAt)
		if ttl > 0 {
			// (#197 R77 follow-up, sa-29): this token-state cache write was
			// fire-and-forget - a failed Set left a stale unrevoked entry in
			// Redis until TTL while the caller saw success. Propagate so the
			// handler can answer degraded (the in-process Revoked flag and
			// the JTI blocklist remain the enforcement paths).
			if err := redisClient.Set(context.Background(), impersonationKeyPrefix+id.String(), data, ttl).Err(); err != nil {
				return fmt.Errorf("refresh impersonation token cache: %w", err)
			}
		}
	}
	return nil
}

// ListActiveImpersonations returns all active impersonation tokens for audit.
func ListActiveImpersonations() []*ImpersonationToken {
	impersonationMu.RLock()
	defer impersonationMu.RUnlock()
	var out []*ImpersonationToken
	for _, t := range impersonationStore {
		if !t.Revoked && time.Now().UTC().Before(t.ExpiresAt) {
			out = append(out, t)
		}
	}
	return out
}

// ResetImpersonationStore clears all tokens (for testing).
func ResetImpersonationStore() {
	impersonationMu.Lock()
	defer impersonationMu.Unlock()
	impersonationStore = make(map[uuid.UUID]*ImpersonationToken)
}

// --- Session Revocation ---

var (
	jtiBlocklistMu sync.RWMutex
	jtiBlocklist   = make(map[string]time.Time) // jti -> revokedAt
	jtiCleanupDone chan struct{}
	// (#786 V5 R32) makes StopJTICleanup idempotent/concurrent-safe.
	jtiCleanupCloseOnce sync.Once
)

// jtiTTL is how long a revoked JTI stays in the blocklist.
// JWTs expire after at most 1 hour, so entries older than that are stale.
const jtiTTL = 2 * time.Hour

func init() {
	// Periodic cleanup of expired JTI blocklist to prevent OOM.
	// Uses a stoppable goroutine pattern to avoid leak on shutdown.
	// Note: expiry notifs + impersonation store cleanup is handled by
	// StartImpersonationCleanup (1-min ticker, context-cancellable).
	jtiCleanupDone = make(chan struct{})
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("JTI cleanup panic: %v", r)
			}
		}()
		jtiTicker := time.NewTicker(10 * time.Minute)
		defer jtiTicker.Stop()
		for {
			select {
			case <-jtiTicker.C:
				// (#498 R286 pattern, sa-50 R44) same per-iteration recover as
				// the impersonation cleanup above.
				func() {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("JTI cleanup tick panicked (loop continues): %v", r)
						}
					}()
					cleanupJTIBlocklist()
				}()
			case <-jtiCleanupDone:
				return
			}
		}
	}()
}

// StopJTICleanup stops the background JTI cleanup goroutine.
func StopJTICleanup() {
	// (#786 V5 R32) the select-default check-then-close was not atomic:
	// two concurrent callers could both take default and double-close
	// (same family as #783 D2). Latent today (zero callers) but exported.
	jtiCleanupCloseOnce.Do(func() {
		if jtiCleanupDone != nil {
			close(jtiCleanupDone)
		}
	})
}

func cleanupJTIBlocklist() {
	cutoff := time.Now().UTC().Add(-jtiTTL)
	jtiBlocklistMu.Lock()
	defer jtiBlocklistMu.Unlock()
	for jti, revokedAt := range jtiBlocklist {
		if revokedAt.Before(cutoff) {
			delete(jtiBlocklist, jti)
		}
	}
}

// RevokeAllUserSessions blocks all JWTs for a user by adding their jtis to the blocklist.
func RevokeAllUserSessions(jtis []string) {
	jtiBlocklistMu.Lock()
	defer jtiBlocklistMu.Unlock()
	now := time.Now().UTC()
	for _, jti := range jtis {
		jtiBlocklist[jti] = now
	}
}

// IsJTIRevoked checks if a JWT's jti has been revoked.
func IsJTIRevoked(jti string) bool {
	jtiBlocklistMu.RLock()
	defer jtiBlocklistMu.RUnlock()
	_, revoked := jtiBlocklist[jti]
	return revoked
}

// ResetJTIMocklist clears the blocklist (for testing).
func ResetJTIBlocklist() {
	jtiBlocklistMu.Lock()
	defer jtiBlocklistMu.Unlock()
	jtiBlocklist = make(map[string]time.Time)
}

// --- JWT Expiry Notification ---

// ExpiryNotification represents a notification to refresh a token before expiry.
type ExpiryNotification struct {
	UserID     uuid.UUID
	TokenID    string
	ExpiresAt  time.Time
	NotifiedAt time.Time
	Message    string
}

var (
	expiryNotifMu  sync.RWMutex
	expiryNotifs   = make(map[uuid.UUID]*ExpiryNotification)
	expiryChannels = make(map[uuid.UUID]chan *ExpiryNotification)
)

// RegisterExpiryChannel creates an SSE channel for JWT expiry notifications.
func RegisterExpiryChannel(userID uuid.UUID) chan *ExpiryNotification {
	expiryNotifMu.Lock()
	defer expiryNotifMu.Unlock()
	// SECURITY: Close existing channel to prevent goroutine leak.
	if old, ok := expiryChannels[userID]; ok {
		close(old)
		delete(expiryChannels, userID)
	}
	ch := make(chan *ExpiryNotification, 1)
	expiryChannels[userID] = ch
	return ch
}

// ScheduleExpiryNotification queues a notification 5 minutes before token expiry.
func ScheduleExpiryNotification(userID uuid.UUID, tokenID string, expiresAt time.Time) {
	expiryNotifMu.Lock()
	defer expiryNotifMu.Unlock()

	notif := &ExpiryNotification{
		UserID:     userID,
		TokenID:    tokenID,
		ExpiresAt:  expiresAt,
		NotifiedAt: time.Now().UTC(),
		Message:    "Your session expires in 5 minutes. Please refresh.",
	}
	expiryNotifs[userID] = notif

	if ch, ok := expiryChannels[userID]; ok {
		select {
		case ch <- notif:
		default: // channel full, skip
		}
	}
}

// GetExpiryNotification returns the last notification for a user.
func GetExpiryNotification(userID uuid.UUID) *ExpiryNotification {
	expiryNotifMu.RLock()
	defer expiryNotifMu.RUnlock()
	return expiryNotifs[userID]
}

// ResetExpiryNotifs clears all notifications (for testing).
func ResetExpiryNotifs() {
	expiryNotifMu.Lock()
	defer expiryNotifMu.Unlock()
	expiryNotifs = make(map[uuid.UUID]*ExpiryNotification)
	for _, ch := range expiryChannels {
		close(ch)
	}
	expiryChannels = make(map[uuid.UUID]chan *ExpiryNotification)
}

func cleanupExpiryNotifs() {
	cutoff := time.Now().UTC().Add(-30 * time.Minute)
	expiryNotifMu.Lock()
	defer expiryNotifMu.Unlock()
	for uid, n := range expiryNotifs {
		if n.ExpiresAt.Before(cutoff) {
			delete(expiryNotifs, uid)
		}
		if ch, ok := expiryChannels[uid]; ok {
			select {
			case <-ch: // drain stale channel
			default:
			}
		}
	}
}

func cleanupImpersonationStore() {
	now := time.Now().UTC()
	impersonationMu.Lock()
	defer impersonationMu.Unlock()
	for id, token := range impersonationStore {
		if now.After(token.ExpiresAt) {
			delete(impersonationStore, id)
		}
	}
}
