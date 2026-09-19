package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BackupRecord tracks a backup operation.
type BackupRecord struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Type        string     `json:"type"`   // full, wal, redis
	Status      string     `json:"status"` // pending, running, completed, failed
	SizeBytes   int64      `json:"size_bytes"`
	Location    string     `json:"location"`
	Encrypted   bool       `json:"encrypted"`
	Verified    bool       `json:"verified"`
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// backupRepo manages backup history in PostgreSQL.
type backupRepo struct {
	pool *pgxpool.Pool
}

func newBackupRepo(pool *pgxpool.Pool) *backupRepo {
	return &backupRepo{pool: pool}
}

func (r *backupRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS backup_history (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID,
			type TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
			size_bytes BIGINT DEFAULT 0, location TEXT DEFAULT '',
			encrypted BOOLEAN DEFAULT FALSE, verified BOOLEAN DEFAULT FALSE,
			started_at TIMESTAMPTZ DEFAULT now(), completed_at TIMESTAMPTZ
		);
		CREATE INDEX IF NOT EXISTS idx_backup_started ON backup_history(started_at DESC);
		CREATE INDEX IF NOT EXISTS idx_backup_tenant ON backup_history(tenant_id);
	`)
	return err
}

func (r *backupRepo) Create(ctx context.Context, b *BackupRecord) error {
	if r.pool == nil {
		return nil
	}
	if b.ID == "" {
		b.ID = uuid.New().String()
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO backup_history (id,tenant_id,type,status,size_bytes,location,encrypted,verified,started_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		b.ID, b.TenantID, b.Type, b.Status, b.SizeBytes, b.Location, b.Encrypted, b.Verified, b.StartedAt)
	return err
}

func (r *backupRepo) List(ctx context.Context, limit int) ([]*BackupRecord, error) {
	if r.pool == nil {
		return []*BackupRecord{}, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id,type,status,size_bytes,location,encrypted,verified,started_at,completed_at FROM backup_history ORDER BY started_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*BackupRecord
	for rows.Next() {
		b := &BackupRecord{}
		if err := rows.Scan(&b.ID, &b.Type, &b.Status, &b.SizeBytes, &b.Location, &b.Encrypted, &b.Verified, &b.StartedAt, &b.CompletedAt); err != nil {
			continue
		}
		result = append(result, b)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *backupRepo) MarkCompleted(ctx context.Context, tenantID, id string, sizeBytes int64, location string) error {
	if r.pool == nil {
		return nil
	}
	now := time.Now().UTC()
	_, err := r.pool.Exec(ctx,
		`UPDATE backup_history SET status='completed', size_bytes=$3, location=$4, completed_at=$2 WHERE id=$1 AND tenant_id=$5`,
		id, now, sizeBytes, location, tenantID)
	return err
}

func (r *backupRepo) MarkVerified(ctx context.Context, tenantID, id string) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `UPDATE backup_history SET verified=TRUE WHERE id=$1 AND tenant_id=$2`, id, tenantID)
	return err
}

// TriggerBackup is NOT IMPLEMENTED: no backup engine (pg_dump + encrypt +
// upload) exists yet. It previously fabricated Status:"completed" records
// with a fake s3:// location and size 0 on every call - a permanently green
// DR dashboard with zero restorable backups (#246 R98). Fail honestly until
// a real engine lands.
func (r *backupRepo) TriggerBackup(ctx context.Context, tenantID, backupType string) (*BackupRecord, error) {
	return nil, errors.New("backup engine not implemented")
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleBackupList(w http.ResponseWriter, r *http.Request) {
	// (#869 R68) backup locations/encryption state - under /api/v1/admin/, so
	// mirror the gateway's platform-only prefix policy in-service.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var backups []*BackupRecord
	if h.backupRepo != nil {
		var err error
		backups, err = h.backupRepo.List(r.Context(), 50)
		if err != nil {
			// (#465 R259) fabricated-success fix: on DB failure the DR
			// dashboard used to show "no backups ever" (200 empty) - the
			// exact ambiguity the honest TriggerBackup 501 (#246 R98)
			// tried to eliminate.
			writeJSONError(w, http.StatusInternalServerError, "failed to list backups")
			return
		}
	}
	if backups == nil {
		backups = []*BackupRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups, "count": len(backups)})
}

func (h *HTTPHandler) handleBackupTrigger(w http.ResponseWriter, r *http.Request) {
	// (#911 R42) gate-first (#908 principle): mutating /api/v1/admin/
	// endpoints mirror the gateway platform-only prefix in-service even
	// while the handler is an honest 501 - handleBackupList already gates.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	backupType := "full"
	if t := r.URL.Query().Get("type"); t != "" {
		backupType = t
	}
	// (#246 R98) honest failure: the backup engine is not implemented. The
	// old path fabricated a completed record (fake s3:// location, size 0)
	// on every request - admins relied on backups that never existed.
	_ = backupType
	writeJSONError(w, http.StatusNotImplemented, "backup engine not implemented")
}

func (h *HTTPHandler) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	// (#911 R42) the mux registers this handler as the /api/v1/admin/backups/
	// fallback, so POST .../{id}/restore lands HERE and used to answer
	// "backup verification not implemented" (wrong surface). Dispatch to
	// the restore handler whose TrimSuffix parses the id correctly.
	if strings.HasSuffix(r.URL.Path, "/restore") {
		h.handleBackupRestore(w, r)
		return
	}
	// (#911 R42) gate-first: see handleBackupTrigger.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/backups/")
	id = strings.TrimSuffix(id, "/verify")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "backup id required")
		return
	}
	// (#246 R98) verifying a backup requires an actual integrity check; the
	// old path flipped a DB flag it never checked and returned unconditional
	// "verified".
	writeJSONError(w, http.StatusNotImplemented, "backup verification not implemented")
}

func (h *HTTPHandler) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	// (#911 R42) gate-first: see handleBackupTrigger. Reachable via the
	// handleBackupVerify fallback dispatch (see there).
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/backups/")
	id = strings.TrimSuffix(id, "/restore")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "backup id required")
		return
	}
	// (#246 R98) honest failure: restore was a stub that returned
	// "restore_initiated" for any id without doing anything.
	writeJSONError(w, http.StatusNotImplemented, "backup restore not implemented")
}

func (h *HTTPHandler) SetBackupRepo(repo *backupRepo) {
	h.backupRepo = repo
}

var _ = json.Marshal
