package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// KeyRotationEntry tracks a key rotation event.
type KeyRotationEntry struct {
	ID             string    `json:"id"`
	KeyType        string    `json:"key_type"` // jwt_signing, scep_ca, webhook_hmac
	OldKeyID       string    `json:"old_key_id"`
	NewKeyID       string    `json:"new_key_id"`
	Status         string    `json:"status"` // active, grace, expired
	RotatedAt      time.Time `json:"rotated_at"`
	GraceExpiresAt time.Time `json:"grace_expires_at"`
}

// ActiveKey tracks currently active keys.
type ActiveKey struct {
	KeyType   string    `json:"key_type"`
	KeyID     string    `json:"key_id"`
	Status    string    `json:"status"` // primary, grace
	CreatedAt time.Time `json:"created_at"`
}

// keyRotationRepo manages key rotation in PG.
type keyRotationRepo struct {
	pool *pgxpool.Pool
}

func newKeyRotationRepo(pool *pgxpool.Pool) *keyRotationRepo {
	return &keyRotationRepo{pool: pool}
}

func (r *keyRotationRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS key_rotation_log (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			key_type TEXT NOT NULL, old_key_id TEXT, new_key_id TEXT NOT NULL,
			status TEXT DEFAULT 'active', rotated_at TIMESTAMPTZ DEFAULT now(),
			grace_expires_at TIMESTAMPTZ
		);
		CREATE INDEX IF NOT EXISTS idx_key_rotation_type ON key_rotation_log(key_type, status);
		-- (#856 R60) single-active invariant: the UPDATE-then-INSERT race in
		-- Rotate() lets a concurrent rotation slip a second active row past
		-- the row-lock recheck; the partial unique index is the storage-level
		-- backstop (migration 074 carries the same DDL for drifted schemas).
		UPDATE key_rotation_log k SET status='grace'
		WHERE k.status='active'
			AND k.id NOT IN (SELECT id FROM key_rotation_log WHERE status='active' AND key_type=k.key_type ORDER BY rotated_at DESC LIMIT 1);
		CREATE UNIQUE INDEX IF NOT EXISTS uq_key_rotation_active ON key_rotation_log(key_type) WHERE status='active';
	`)
	return err
}

// errKeyRotationConflict (#856 R60): a concurrent rotation of the same
// key type committed first; the partial unique index turned our INSERT
// into a 23505 so the tx rolled back - the caller surfaces 409, not 500.
var errKeyRotationConflict = errors.New("concurrent key rotation in flight")

// classifyRotateInsertErr maps the INSERT failure from Rotate() to its
// caller-facing error: unique-violation (uq_key_rotation_active) becomes
// the conflict sentinel; everything else passes through untouched.
func classifyRotateInsertErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return errKeyRotationConflict
	}
	return err
}

func (r *keyRotationRepo) Rotate(ctx context.Context, keyType string, graceDays int) (*KeyRotationEntry, error) {
	if graceDays <= 0 {
		graceDays = 7
	}
	now := time.Now().UTC()
	newKeyID := uuid.New().String()
	entry := &KeyRotationEntry{
		ID: uuid.New().String(), KeyType: keyType,
		NewKeyID: newKeyID, Status: "active",
		RotatedAt: now, GraceExpiresAt: now.Add(time.Duration(graceDays) * 24 * time.Hour),
	}
	if r.pool != nil {
		// (#54 R28) Single transaction: previously the grace UPDATE ran
		// outside any tx with its error discarded - an INSERT failure left
		// the key type with zero active keys, and concurrent rotations could
		// produce two active rows. Row locks taken by the UPDATE serialize
		// concurrent rotations of the same key type.
		tx, txErr := r.pool.Begin(ctx)
		if txErr != nil {
			return nil, txErr
		}
		defer tx.Rollback(ctx) // no-op after commit
		// Mark previous active keys as grace.
		if _, uErr := tx.Exec(ctx, `UPDATE key_rotation_log SET status='grace' WHERE key_type=$1 AND status='active'`, keyType); uErr != nil {
			return nil, uErr
		}
		// Capture the superseded key for the audit trail (#54: OldKeyID was
		// never assigned, breaking the rotation chain). No rows = first rotation.
		// (#54 R29) Only ErrNoRows (first rotation) is tolerable here; any
		// other error must abort the tx - previously every error was
		// swallowed and the rotation committed with a broken audit chain.
		if sErr := tx.QueryRow(ctx, `SELECT new_key_id FROM key_rotation_log WHERE key_type=$1 AND status='grace' ORDER BY rotated_at DESC LIMIT 1`, keyType).Scan(&entry.OldKeyID); sErr != nil && !errors.Is(sErr, pgx.ErrNoRows) {
			return nil, sErr
		}
		if _, iErr := tx.Exec(ctx,
			`INSERT INTO key_rotation_log (id,key_type,old_key_id,new_key_id,status,grace_expires_at) VALUES ($1,$2,$3,$4,$5,$6)`,
			entry.ID, entry.KeyType, entry.OldKeyID, entry.NewKeyID, entry.Status, entry.GraceExpiresAt); iErr != nil {
			// (#856 R60) 23505 from uq_key_rotation_active = a concurrent
			// rotation won the race; report it as conflict, not infra noise.
			return nil, classifyRotateInsertErr(iErr)
		}
		if cErr := tx.Commit(ctx); cErr != nil {
			return nil, cErr
		}
	}
	return entry, nil
}

func (r *keyRotationRepo) ListActiveKeys(ctx context.Context) ([]*ActiveKey, error) {
	if r.pool == nil {
		return []*ActiveKey{}, nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT key_type,new_key_id,status,rotated_at FROM key_rotation_log WHERE status IN ('active','grace') ORDER BY rotated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*ActiveKey
	for rows.Next() {
		k := &ActiveKey{}
		// (#587 R29) scan failures must surface: silently dropping an
		// active/grace key made the API report truncated key inventories
		// (operators could deregister grace keys verification still trusts).
		if err := rows.Scan(&k.KeyType, &k.KeyID, &k.Status, &k.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (r *keyRotationRepo) ListHistory(ctx context.Context, limit int) ([]*KeyRotationEntry, error) {
	if r.pool == nil {
		return []*KeyRotationEntry{}, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id,key_type,COALESCE(old_key_id,''),new_key_id,status,rotated_at,grace_expires_at FROM key_rotation_log ORDER BY rotated_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*KeyRotationEntry
	for rows.Next() {
		e := &KeyRotationEntry{}
		if err := rows.Scan(&e.ID, &e.KeyType, &e.OldKeyID, &e.NewKeyID, &e.Status, &e.RotatedAt, &e.GraceExpiresAt); err != nil {
			// (#587 R29) fail honest - truncated history masqueraded as 200.
			return nil, err
		}
		result = append(result, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ExpireGrace marks grace-period keys as expired.
func (r *keyRotationRepo) ExpireGrace(ctx context.Context) (int, error) {
	if r.pool == nil {
		return 0, nil
	}
	tag, err := r.pool.Exec(ctx, `UPDATE key_rotation_log SET status='expired' WHERE status='grace' AND grace_expires_at < now()`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// GenerateECDSAKeyPair creates a new P-256 keypair (for JWT signing).
func GenerateECDSAKeyPair() (string, string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	privBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return "", "", err
	}
	privPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privBytes}))
	pubBytes, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return "", "", err
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubBytes}))
	return privPEM, pubPEM, nil
}

// --- HTTP Handlers ---

func (h *Handler) handleKeyList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#456 R245) same #421 R218 defense-in-depth as the rotate POST: the
	// active-key list (incl. jwt_signing kid) is platform control-plane
	// reconnaissance material - not for unauthenticated callers.
	// (R487 sa-65) admin -> platform, symmetric with the rotate gate.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var keys []*ActiveKey
	if h.keyRotationRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "key rotation store unavailable")
		return
	}
	keys, err := h.keyRotationRepo.ListActiveKeys(r.Context())
	if err != nil {
		// (#54 R29) Surface the cause server-side - previously a silent 500.
		writeInternalError(w, "list active keys", err)
		return
	}
	if keys == nil {
		keys = []*ActiveKey{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys, "count": len(keys)})
}

func (h *Handler) handleKeyRotate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#421 R218) defense-in-depth: the gateway admin prefix protects
	// routed traffic, but rotating JWT-signing/SCEP-CA/webhook-HMAC keys
	// deserves the in-service predicate too (#416/#418 convention).
	// (R487 sa-65) admin -> platform: keys are instance-global, the gateway
	// mirrors this route as platform-only - the #410 direct-connect leg is
	// all this gate defends, so it must not be weaker than the mirror.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	keyType := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/keys/rotate/")
	validTypes := map[string]bool{"jwt_signing": true, "scep_ca": true, "webhook_hmac": true}
	if !validTypes[keyType] {
		writeError(w, http.StatusBadRequest, "type must be jwt_signing, scep_ca, or webhook_hmac")
		return
	}
	if h.keyRotationRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "key rotation store unavailable")
		return
	}
	// (#54 R28) Previously `entry, _ =` swallowed DB failures and then
	// fabricated a successful "rotated" entry - the admin saw success with
	// no row in key_rotation_log.
	entry, err := h.keyRotationRepo.Rotate(r.Context(), keyType, 7)
	if err != nil {
		// (#856 R60) a lost race against a concurrent rotation is a 409,
		// not a 500 - the winner's rotation is already in effect.
		if errors.Is(err, errKeyRotationConflict) {
			writeError(w, http.StatusConflict, "concurrent rotation in flight - retry")
			return
		}
		// (#54 R29) Surface the cause server-side - previously a silent 500.
		writeInternalError(w, "rotate "+keyType, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "rotated", "entry": entry})
	// (R488 sa-70 #740) global key material (jwt_signing/scep_ca/webhook_hmac)
	// rotations left no forensic trail while ordinary API-key rotations did.
	h.publishAuditEventWithMeta(r, "auth.key_rotation.rotate", "success", "key_rotation", keyType, uuid.Nil, map[string]any{"key_type": keyType})
}

func (h *Handler) handleKeyHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#456 R245) rotation timeline = key-lifecycle reconnaissance; gate
	// matches the rotate POST's in-service predicate.
	// (R487 sa-65) admin -> platform, symmetric with the rotate gate.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var history []*KeyRotationEntry
	if h.keyRotationRepo == nil {
		writeError(w, http.StatusServiceUnavailable, "key rotation store unavailable")
		return
	}
	history, err := h.keyRotationRepo.ListHistory(r.Context(), 50)
	if err != nil {
		// (#54 R29) Surface the cause server-side - previously a silent 500.
		writeInternalError(w, "list key rotation history", err)
		return
	}
	if history == nil {
		history = []*KeyRotationEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": history, "count": len(history)})
}

func (h *Handler) SetKeyRotationRepo(repo *keyRotationRepo) {
	h.keyRotationRepo = repo
}

var _ = json.Marshal
var _ = fmt.Sprintf
