package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NHIRiskPGRepo persists NHI risk data to PostgreSQL.
// When pool is nil, uses in-memory maps for dev/test compatibility.
type NHIRiskPGRepo struct {
	pool      *pgxpool.Pool
	mu        sync.RWMutex
	memScores map[uuid.UUID]*NHIRiskScore
	memBase   map[string][]*NHIBehaviorBaseline
}

// NewNHIRiskPGRepo creates a new PG-backed NHI risk repo (exported).
func NewNHIRiskPGRepo(pool *pgxpool.Pool) *NHIRiskPGRepo {
	return newNHIRiskPGRepo(pool)
}

func newNHIRiskPGRepo(pool *pgxpool.Pool) *NHIRiskPGRepo {
	return &NHIRiskPGRepo{pool: pool}
}

func (r *NHIRiskPGRepo) EnsureSchema(ctx context.Context) error {
	if r == nil || r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS nhi_risk_scores (
			nhi_id       UUID NOT NULL,
			score        INTEGER NOT NULL DEFAULT 0,
			level        TEXT NOT NULL DEFAULT 'low',
			signals      JSONB DEFAULT '{}'::jsonb,
			evaluated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			PRIMARY KEY (nhi_id, evaluated_at)
		);
		CREATE INDEX IF NOT EXISTS idx_nhi_risk_nhi ON nhi_risk_scores(nhi_id);
		CREATE TABLE IF NOT EXISTS nhi_behavior_baselines (
			id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			nhi_id            TEXT NOT NULL,
			endpoint          TEXT NOT NULL,
			avg_calls_per_hour DOUBLE PRECISION DEFAULT 0,
			std_calls_per_hour DOUBLE PRECISION DEFAULT 0,
			known_ips         TEXT[] DEFAULT '{}',
			known_hours       INTEGER[] DEFAULT '{}',
			total_calls       BIGINT DEFAULT 0,
			first_seen        TIMESTAMPTZ DEFAULT now(),
			last_seen         TIMESTAMPTZ DEFAULT now(),
			UNIQUE(nhi_id, endpoint)
		);
		CREATE INDEX IF NOT EXISTS idx_nhi_baseline_nhi ON nhi_behavior_baselines(nhi_id);
	`)
	return err
}

// SaveRiskScore persists a risk score evaluation.
func (r *NHIRiskPGRepo) SaveRiskScore(ctx context.Context, score *NHIRiskScore) error {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.memScores == nil {
			r.memScores = make(map[uuid.UUID]*NHIRiskScore)
		}
		r.memScores[score.NHIID] = score
		return nil
	}
	signalsJSON, _ := json.Marshal(score.Signals)
	_, err := r.pool.Exec(ctx,
		`INSERT INTO nhi_risk_scores (nhi_id, score, level, signals, evaluated_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (nhi_id, evaluated_at) DO NOTHING`,
		score.NHIID, score.Score, score.Level, signalsJSON, score.EvaluatedAt)
	return err
}

// GetRiskScore returns the latest risk score for an NHI.
// (#458 R247) tenant-bound: risk rows carry no tenant column, so the read
// JOINs nhi_identities (the R125 id+tenant predicate table). A uuid.Nil
// tenantID means "explicit unbound" and is honored only on the in-memory
// path (tests that seed memScores directly); the PG path always binds.
func (r *NHIRiskPGRepo) GetRiskScore(ctx context.Context, tenantID, nhiID uuid.UUID) (*NHIRiskScore, error) {
	if r.pool == nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		if r.memScores == nil {
			return nil, nil
		}
		if tenantID != uuid.Nil {
			// in-memory rows carry no tenant attribution - fail closed
			return nil, nil
		}
		return r.memScores[nhiID], nil
	}
	row := r.pool.QueryRow(ctx,
		`SELECT rs.nhi_id, rs.score, rs.level, rs.signals, rs.evaluated_at
		 FROM nhi_risk_scores rs
		 JOIN nhi_identities i ON i.id = rs.nhi_id AND i.tenant_id = $1
		 WHERE rs.nhi_id = $2 ORDER BY rs.evaluated_at DESC LIMIT 1`, tenantID, nhiID)

	s := &NHIRiskScore{}
	var signalsJSON []byte
	err := row.Scan(&s.NHIID, &s.Score, &s.Level, &signalsJSON, &s.EvaluatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(signalsJSON, &s.Signals)
	return s, nil
}

// ListHighRisk returns all NHIs with score >= threshold.
// (#458 R247) tenant-bound via the same nhi_identities JOIN as
// GetRiskScore; uuid.Nil = explicit unbound (mem tests only).
func (r *NHIRiskPGRepo) ListHighRisk(ctx context.Context, tenantID uuid.UUID, threshold int) ([]*NHIRiskScore, error) {
	if r.pool == nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		var result []*NHIRiskScore
		if r.memScores != nil && tenantID == uuid.Nil {
			for _, s := range r.memScores {
				if s.Score >= threshold {
					result = append(result, s)
				}
			}
		}
		// (#176 R70) bound the result like the SQL LIMIT below (mem fallback parity).
		if len(result) > 500 {
			result = result[:500]
		}
		return result, nil
	}
	// (#176 R70) 90-day window + LIMIT 500: the table is append-only (one row per
	// scan via EvaluateRisk) and the query previously returned one row per NHI
	// over the ENTIRE history, growing linearly with zero retention.
	rows, err := r.pool.Query(ctx,
		`SELECT DISTINCT ON (rs.nhi_id) rs.nhi_id, rs.score, rs.level, rs.signals, rs.evaluated_at
		 FROM nhi_risk_scores rs
		 JOIN nhi_identities i ON i.id = rs.nhi_id AND i.tenant_id = $1
		 WHERE rs.score >= $2 AND rs.evaluated_at > now() - interval '90 days'
		 ORDER BY rs.nhi_id, rs.evaluated_at DESC LIMIT 500`, tenantID, threshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*NHIRiskScore
	for rows.Next() {
		s := &NHIRiskScore{}
		var signalsJSON []byte
		if err := rows.Scan(&s.NHIID, &s.Score, &s.Level, &signalsJSON, &s.EvaluatedAt); err != nil {
			continue
		}
		_ = json.Unmarshal(signalsJSON, &s.Signals)
		result = append(result, s)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// SaveBaseline upserts a behavior baseline for an NHI endpoint.
func (r *NHIRiskPGRepo) SaveBaseline(ctx context.Context, b *NHIBehaviorBaseline) error {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.memBase == nil {
			r.memBase = make(map[string][]*NHIBehaviorBaseline)
		}
		r.memBase[b.NHIID] = append(r.memBase[b.NHIID], b)
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO nhi_behavior_baselines (nhi_id, endpoint, avg_calls_per_hour, std_calls_per_hour,
		    known_ips, known_hours, total_calls, first_seen, last_seen)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (nhi_id, endpoint) DO UPDATE SET
		   avg_calls_per_hour = EXCLUDED.avg_calls_per_hour,
		   std_calls_per_hour = EXCLUDED.std_calls_per_hour,
		   known_ips = EXCLUDED.known_ips,
		   known_hours = EXCLUDED.known_hours,
		   total_calls = EXCLUDED.total_calls,
		   last_seen = EXCLUDED.last_seen`,
		b.NHIID, b.Endpoint, b.AvgCallsPerHour, b.StdCallsPerHour,
		b.KnownIPs, b.KnownHours, b.TotalCalls, b.FirstSeen, b.LastSeen)
	return err
}

// GetBaselines returns all baselines for an NHI.
func (r *NHIRiskPGRepo) GetBaselines(ctx context.Context, nhiID string) ([]*NHIBehaviorBaseline, error) {
	if r.pool == nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		if r.memBase == nil {
			return nil, nil
		}
		return r.memBase[nhiID], nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT nhi_id, endpoint, avg_calls_per_hour, std_calls_per_hour,
		        known_ips, known_hours, total_calls, first_seen, last_seen
		 FROM nhi_behavior_baselines WHERE nhi_id = $1`, nhiID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*NHIBehaviorBaseline
	for rows.Next() {
		b := &NHIBehaviorBaseline{}
		if err := rows.Scan(&b.NHIID, &b.Endpoint, &b.AvgCallsPerHour, &b.StdCallsPerHour,
			&b.KnownIPs, &b.KnownHours, &b.TotalCalls, &b.FirstSeen, &b.LastSeen); err != nil {
			continue
		}
		result = append(result, b)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// NHIPGRepo persists NHI identities to PostgreSQL (replaces in-memory map in service layer).
type NHIPGRepo struct {
	pool *pgxpool.Pool
}

// NewNHIPGRepo creates a new PG-backed NHI identity repo (exported).
// ErrNHINotFound (#306 R125) no row matched the id+tenant predicate.
var ErrNHINotFound = errors.New("nhi not found")

// ErrNHIStorageUnavailable (#487-family R278) the PG backend is not wired;
// write paths must fail honestly instead of reporting a no-op as success
// (the #299 fabrication pattern).
var ErrNHIStorageUnavailable = errors.New("nhi storage unavailable")

func NewNHIPGRepo(pool *pgxpool.Pool) *NHIPGRepo {
	return newNHIPGRepo(pool)
}

func newNHIPGRepo(pool *pgxpool.Pool) *NHIPGRepo {
	return &NHIPGRepo{pool: pool}
}

func (r *NHIPGRepo) EnsureSchema(ctx context.Context) error {
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS nhi_identities (
			id         TEXT PRIMARY KEY,
			tenant_id  UUID,
			type       TEXT NOT NULL DEFAULT 'service_account',
			name       TEXT NOT NULL,
			status     TEXT NOT NULL DEFAULT 'active',
			owner      TEXT DEFAULT '',
			metadata   JSONB DEFAULT '{}'::jsonb,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			last_used  TIMESTAMPTZ
		);
		CREATE INDEX IF NOT EXISTS idx_nhi_tenant ON nhi_identities(tenant_id);
		CREATE INDEX IF NOT EXISTS idx_nhi_status ON nhi_identities(status);
		-- (#890 R30) composite backing the inventory list ORDER BY created_at DESC
		CREATE INDEX IF NOT EXISTS idx_nhi_tenant_created ON nhi_identities(tenant_id, created_at DESC);
	`)
	return err
}

// RegisterNHI creates or updates an NHI identity.
func (r *NHIPGRepo) RegisterNHI(ctx context.Context, id, tenantID, nhiType, name, owner string, metadata map[string]any) error {
	if r.pool == nil {
		return nil
	}
	metaJSON, _ := json.Marshal(metadata)
	_, err := r.pool.Exec(ctx,
		`INSERT INTO nhi_identities (id, tenant_id, type, name, status, owner, metadata, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, 'active', $5, $6, now(), now())
		 ON CONFLICT (id) DO UPDATE SET name = $4, owner = $5, metadata = $6, updated_at = now()`,
		id, tenantID, nhiType, name, owner, metaJSON)
	return err
}

// NHIListFilter (#890 R30) carries the inventory list pushdown params.
// Type/Status become SQL WHERE predicates; Limit/Offset are clamped in
// buildNHIListQuery so callers cannot inject unbounded scans.
type NHIListFilter struct {
	Type   string
	Status string
	Limit  int
	Offset int
}

const nhiListDefaultLimit = 200 // consents-history LIMIT 200 canon
const nhiListMaxLimit = 1000    // applyUsersListPaging cap canon
const nhiListMaxOffset = 100000 // deep-page cap canon

// buildNHIListQuery returns the tenant-scoped list SQL with type/status
// pushdown and a clamped LIMIT/OFFSET. Pure function so the SQL shape is
// directly pinnable in tests (repo holds a concrete *pgxpool.Pool).
// $1 is always tenantID.
func buildNHIListQuery(tenantID uuid.UUID, f NHIListFilter) (string, []any) {
	limit := f.Limit
	if limit <= 0 {
		limit = nhiListDefaultLimit
	}
	if limit > nhiListMaxLimit {
		limit = nhiListMaxLimit
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > nhiListMaxOffset {
		offset = nhiListMaxOffset
	}
	var sb strings.Builder
	sb.WriteString(`SELECT id, type, name, status, owner, metadata, created_at, updated_at, last_used
		  FROM nhi_identities WHERE tenant_id = $1`)
	args := []any{tenantID}
	next := 2
	if f.Type != "" {
		sb.WriteString(fmt.Sprintf(" AND type = $%d", next))
		args = append(args, f.Type)
		next++
	}
	if f.Status != "" {
		sb.WriteString(fmt.Sprintf(" AND status = $%d", next))
		args = append(args, f.Status)
		next++
	}
	sb.WriteString(fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d OFFSET $%d", next, next+1))
	args = append(args, limit, offset)
	return sb.String(), args
}

// ListNHI returns NHI identities for a tenant with type/status pushdown and
// a clamped LIMIT/OFFSET (#890 R30: previously full-table per-tenant scan,
// in-memory filtering, and unbounded response size).
func (r *NHIPGRepo) ListNHI(ctx context.Context, tenantID uuid.UUID, f NHIListFilter) ([]map[string]any, error) {
	if r.pool == nil {
		return nil, nil
	}
	q, args := buildNHIListQuery(tenantID, f)
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []map[string]any
	for rows.Next() {
		var id, typ, name, status, owner string
		var metaJSON []byte
		var createdAt, updatedAt time.Time
		var lastUsed *time.Time
		if err := rows.Scan(&id, &typ, &name, &status, &owner, &metaJSON, &createdAt, &updatedAt, &lastUsed); err != nil {
			continue
		}
		entry := map[string]any{
			"id": id, "type": typ, "name": name, "status": status, "owner": owner,
			"created_at": createdAt, "updated_at": updatedAt,
		}
		if lastUsed != nil {
			entry["last_used"] = *lastUsed
		}
		if len(metaJSON) > 0 {
			var meta map[string]any
			_ = json.Unmarshal(metaJSON, &meta)
			entry["metadata"] = meta
		}
		result = append(result, entry)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// GetNHI returns a single NHI by ID.
func (r *NHIPGRepo) GetNHI(ctx context.Context, id string) (map[string]any, error) {
	if r.pool == nil {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id, type, name, status, owner, metadata, created_at, updated_at, last_used
		 FROM nhi_identities WHERE id = $1`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err() // (#172 R71) nil,nil on empty preserved; iteration error no longer masked as not-found
	}
	var id2, typ, name, status, owner string
	var metaJSON []byte
	var createdAt, updatedAt time.Time
	var lastUsed *time.Time
	if err := rows.Scan(&id2, &typ, &name, &status, &owner, &metaJSON, &createdAt, &updatedAt, &lastUsed); err != nil {
		return nil, err
	}
	entry := map[string]any{
		"id": id2, "type": typ, "name": name, "status": status, "owner": owner,
		"created_at": createdAt, "updated_at": updatedAt,
	}
	if lastUsed != nil {
		entry["last_used"] = *lastUsed
	}
	return entry, nil
}

// NHIExistsForTenant is the R125 id+tenant ownership predicate used to
// bind risk WRITES (#458 R247): the risk scan arm must not let a
// tenant:admin poison another tenant's NHI scores/baselines.
func (r *NHIPGRepo) NHIExistsForTenant(ctx context.Context, id string, tenantID uuid.UUID) (bool, error) {
	if r.pool == nil {
		return false, nil
	}
	var one int
	err := r.pool.QueryRow(ctx,
		`SELECT 1 FROM nhi_identities WHERE id = $1 AND tenant_id = $2`, id, tenantID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// DecommissionNHI marks an NHI as decommissioned.
// (#306 R125) tenant-scoped: the bare id predicate would let any tenant
// decommission any other tenant's NHI once the PG backend is wired.
func (r *NHIPGRepo) DecommissionNHI(ctx context.Context, tenantID uuid.UUID, id string) error {
	// (#487-family R278) nil-pool previously returned nil - a decommission
	// that never happened was reported as success all the way up to the
	// HTTP 200. Read paths keep the empty-result degraded mode; this WRITE
	// path now fails honestly (handler maps it to 500).
	if r.pool == nil {
		return ErrNHIStorageUnavailable
	}
	tag, err := r.pool.Exec(ctx,
		`UPDATE nhi_identities SET status = 'decommissioned', updated_at = now()
		 WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNHINotFound
	}
	return nil
}

// ListOrphans returns NHIs not used since the threshold.
func (r *NHIPGRepo) ListOrphans(ctx context.Context, tenantID uuid.UUID, thresholdDays int) ([]map[string]any, error) {
	if r.pool == nil {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id, name, type, status, last_used, GREATEST(now() - COALESCE(last_used, created_at), interval '0') as age
		 FROM nhi_identities
		 WHERE tenant_id = $1 AND status = 'active'
		   AND (last_used IS NULL OR last_used < now() - make_interval(days => $2))
		 ORDER BY last_used NULLS FIRST`, tenantID, thresholdDays)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []map[string]any
	for rows.Next() {
		var id, name, typ, status string
		var lastUsed *time.Time
		var ageStr string
		if err := rows.Scan(&id, &name, &typ, &status, &lastUsed, &ageStr); err != nil {
			continue
		}
		entry := map[string]any{
			"id": id, "name": name, "type": typ, "status": status, "age": ageStr,
		}
		if lastUsed != nil {
			entry["last_used"] = *lastUsed
		}
		result = append(result, entry)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}
