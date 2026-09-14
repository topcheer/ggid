package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ConsentRecord represents a user's consent grant.
type ConsentRecord struct {
	ID              uuid.UUID  `json:"id"`
	TenantID        uuid.UUID  `json:"tenant_id"`
	UserID          string     `json:"user_id"`
	ClientID        string     `json:"client_id,omitempty"`
	Purpose         string     `json:"purpose"`
	Scopes          []string   `json:"scopes"`
	Status          string     `json:"status"` // active, withdrawn, expired
	PolicyVersion   string     `json:"policy_version"`
	GrantedAt       time.Time  `json:"granted_at"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	WithdrawnAt     *time.Time `json:"withdrawn_at,omitempty"`
	WithdrawnReason string     `json:"withdrawn_reason,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// ConsentPurpose defines a purpose for which consent can be granted.
type ConsentPurpose struct {
	ID            uuid.UUID `json:"id"`
	TenantID      uuid.UUID `json:"tenant_id"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	DefaultScopes []string  `json:"default_scopes"`
	Required      bool      `json:"required"`
	PolicyVersion string    `json:"policy_version"`
	Enabled       bool      `json:"enabled"`
}

// consentRepo manages consent records in PostgreSQL.
type consentRepo struct {
	pool *pgxpool.Pool
}

func newConsentRepo(pool *pgxpool.Pool) *consentRepo {
	return &consentRepo{pool: pool}
}

func (r *consentRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS consent_records (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL, user_id TEXT NOT NULL,
			client_id TEXT DEFAULT '', purpose TEXT NOT NULL,
			scopes TEXT[] DEFAULT '{}', status TEXT DEFAULT 'active',
			policy_version TEXT DEFAULT '1.0',
			granted_at TIMESTAMPTZ DEFAULT now(), expires_at TIMESTAMPTZ,
			withdrawn_at TIMESTAMPTZ, withdrawn_reason TEXT,
			created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_consent_tenant_user ON consent_records(tenant_id, user_id);
		CREATE INDEX IF NOT EXISTS idx_consent_status ON consent_records(tenant_id, status);
		CREATE INDEX IF NOT EXISTS idx_consent_client ON consent_records(client_id, user_id);
		CREATE TABLE IF NOT EXISTS consent_purposes (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL, name TEXT NOT NULL, description TEXT DEFAULT '',
			default_scopes TEXT[] DEFAULT '{}', required BOOLEAN DEFAULT FALSE,
			policy_version TEXT DEFAULT '1.0', enabled BOOLEAN DEFAULT TRUE,
			created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_consent_purpose_name ON consent_purposes(tenant_id, name);
	`)
	return err
}

func (r *consentRepo) Grant(ctx context.Context, c *ConsentRecord) error {
	if r.pool == nil {
		return nil
	}
	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}
	_, err := r.pool.Exec(ctx, `INSERT INTO consent_records (id,tenant_id,user_id,client_id,purpose,scopes,status,policy_version,granted_at,expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		c.ID, c.TenantID, c.UserID, c.ClientID, c.Purpose, c.Scopes, c.Status, c.PolicyVersion, c.GrantedAt, c.ExpiresAt)
	return err
}

func (r *consentRepo) Withdraw(ctx context.Context, id, tenantID uuid.UUID, reason string) error {
	if r.pool == nil {
		return nil
	}
	now := time.Now().UTC()
	// SECURITY: tenant_id filter prevents cross-tenant consent withdrawal.
	_, err := r.pool.Exec(ctx, `UPDATE consent_records SET status='withdrawn', withdrawn_at=$2, withdrawn_reason=$3, updated_at=now() WHERE id=$1 AND tenant_id=$4`, id, now, reason, tenantID)
	return err
}

func (r *consentRepo) List(ctx context.Context, tenantID uuid.UUID, userID string, status string) ([]*ConsentRecord, error) {
	if r.pool == nil {
		return []*ConsentRecord{}, nil
	}
	// (#175-perf R261) LIMIT 200 mirrors the sibling list-endpoint
	// convention (idx_consent_tenant_user keeps this cheap; pathological
	// per-user cardinality no longer paginates the whole table).
	q := `SELECT id,tenant_id,user_id,client_id,purpose,scopes,status,policy_version,granted_at,expires_at,withdrawn_at,withdrawn_reason,created_at FROM consent_records WHERE tenant_id=$1 AND user_id=$2`
	args := []any{tenantID, userID}
	if status != "" {
		q += ` AND status=$3 ORDER BY created_at DESC LIMIT 200`
		args = append(args, status)
	} else {
		q += ` ORDER BY created_at DESC LIMIT 200`
	}
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*ConsentRecord
	for rows.Next() {
		c := &ConsentRecord{}
		if err := rows.Scan(&c.ID, &c.TenantID, &c.UserID, &c.ClientID, &c.Purpose, &c.Scopes, &c.Status, &c.PolicyVersion, &c.GrantedAt, &c.ExpiresAt, &c.WithdrawnAt, &c.WithdrawnReason, &c.CreatedAt); err != nil {
			continue
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil { // (#172 R69)
		return nil, err
	}
	return result, nil
}

func (r *consentRepo) HasValidConsent(ctx context.Context, tenantID uuid.UUID, userID, purpose string) (bool, error) {
	if r.pool == nil {
		return false, nil
	}
	var count int
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM consent_records WHERE tenant_id=$1 AND user_id=$2 AND purpose=$3 AND status='active' AND (expires_at IS NULL OR expires_at > now())`, tenantID, userID, purpose).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *consentRepo) PurgeUser(ctx context.Context, tenantID uuid.UUID, userID string) (int64, error) {
	if r.pool == nil {
		return 0, nil
	}
	tag, err := r.pool.Exec(ctx, `DELETE FROM consent_records WHERE tenant_id=$1 AND user_id=$2`, tenantID, userID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// --- API Handlers ---

func (h *HTTPHandler) handleConsentRegistry(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Use tenant from JWT context (set by gateway), not client header.
	// X-User-ID also comes from gateway-verified JWT claims.
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		writeJSONError(w, http.StatusUnauthorized, "authentication and tenant context required")
		return
	}
	callerUser := r.Header.Get("X-User-ID")
	tenantID := tc.TenantID
	if callerUser == "" {
		writeJSONError(w, http.StatusUnauthorized, "authentication and tenant context required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		// List consent records from DB — caller may only read their own.
		userID := r.URL.Query().Get("user_id")
		if userID == "" {
			userID = callerUser
		}
		if userID != callerUser {
			writeJSONError(w, http.StatusForbidden, "cannot read other users' consents")
			return
		}
		status := r.URL.Query().Get("status")
		var records []*ConsentRecord
		if h.consentRepo != nil {
			var err error
			records, err = h.consentRepo.List(r.Context(), tenantID, userID, status)
			if err != nil {
				// (#280 R113) an empty consent history served as 200 is a
				// dishonest success on a privacy/compliance surface - a
				// data-subject request or audit must not read 'zero grants
				// on file' when the store is merely unreachable.
				writeJSONError(w, http.StatusInternalServerError, "failed to list consent records")
				return
			}
			// Migration window: pre-fix records were stored with tenant_id
			// = uuid.Nil — merge the caller's legacy records so they don't
			// silently disappear.
			legacy, lerr := h.consentRepo.List(r.Context(), uuid.Nil, userID, status)
			if lerr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list consent records")
				return
			}
			records = append(records, legacy...)
		}
		if records == nil {
			records = []*ConsentRecord{}
		}
		// Compute summary.
		active, expired, revoked := 0, 0, 0
		byPurpose := map[string]int{}
		for _, c := range records {
			byPurpose[c.Purpose]++
			switch c.Status {
			case "active":
				active++
			case "expired":
				expired++
			case "withdrawn":
				revoked++
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"records": records, "total": len(records),
			"total_active": active, "total_expired": expired, "total_revoked": revoked,
			"by_purpose": byPurpose,
		})

	case http.MethodPost:
		// Grant consent.
		var req struct {
			UserID   string   `json:"user_id"`
			Purpose  string   `json:"purpose"`
			Scopes   []string `json:"scopes"`
			ClientID string   `json:"client_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.UserID == "" || req.Purpose == "" {
			writeJSONError(w, http.StatusBadRequest, "user_id and purpose required")
			return
		}
		// (#471 R265) caps into TEXT columns with no DB backstop (sibling
		// conventions: purpose 256, array 100).
		if len(req.Purpose) > 256 {
			writeJSONError(w, http.StatusBadRequest, "purpose too long (max 256)")
			return
		}
		if len(req.Scopes) > 100 {
			writeJSONError(w, http.StatusBadRequest, "too many scopes (max 100)")
			return
		}
		// (#531 R311) element shape gate mirroring the purpose cap: an
		// oversized scope string flowed verbatim into the echoed record (and
		// the TEXT column) - the sibling oauth canon (client_scope
		// FilterSafeScopes) cannot be reused here (different service), so a
		// per-element length cap is the honest equivalent for this family.
		for _, sc := range req.Scopes {
			if sc == "" || len(sc) > 256 {
				writeJSONError(w, http.StatusBadRequest, "each scope must be 1..256 characters")
				return
			}
		}
		// Caller may only grant consent for themselves.
		if req.UserID != callerUser {
			writeJSONError(w, http.StatusForbidden, "cannot grant consent for other users")
			return
		}
		c := &ConsentRecord{
			TenantID: tenantID, UserID: req.UserID, ClientID: req.ClientID,
			Purpose: req.Purpose, Scopes: req.Scopes, Status: "active",
			PolicyVersion: "1.0", GrantedAt: time.Now().UTC(),
		}
		if h.consentRepo != nil {
			// (#531 R311) the Grant error was ignored: a failed persist still
			// answered 201 with the in-memory record (fabricated success,
			// #53 family cousin) - the same repo returns errors elsewhere.
			if err := h.consentRepo.Grant(r.Context(), c); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist consent")
				return
			}
		}
		writeJSON(w, http.StatusCreated, c)

	case http.MethodDelete:
		// Withdraw consent.
		idStr := r.URL.Query().Get("id")
		reason := r.URL.Query().Get("reason")
		id, err := uuid.Parse(idStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "valid id required")
			return
		}
		if h.consentRepo != nil {
			// Ownership check: previously any authenticated caller could
			// withdraw ANY user's consent by ID (R-cron3 P1 residual BOLA).
			owned := false
			recs, _ := h.consentRepo.List(r.Context(), tenantID, callerUser, "")
			legacy, _ := h.consentRepo.List(r.Context(), uuid.Nil, callerUser, "")
			for _, rc := range append(recs, legacy...) {
				if rc.ID == id {
					owned = true
					break
				}
			}
			if !owned {
				writeJSONError(w, http.StatusNotFound, "consent not found")
				return
			}
			if err := h.consentRepo.Withdraw(r.Context(), id, tenantID, reason); err != nil {
				// (#641 R48) Grant above fails honestly (#531) but the Withdraw
				// error was dropped - revocations must not be fabricated.
				writeServiceError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "withdrawn", "id": idStr})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) SetConsentRepo(repo *consentRepo) {
	h.consentRepo = repo
}

var _ = strings.TrimSpace
var _ = fmt.Sprintf
