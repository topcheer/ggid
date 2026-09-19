package server

import (
	"context"
	"encoding/json"
	"fmt"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReviewSchedule defines an automated recurring access review.
type ReviewSchedule struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"tenant_id"`
	ScopeType      string     `json:"scope_type"` // user, group, role, app
	ScopeID        string     `json:"scope_id"`
	FrequencyDays  int        `json:"frequency_days"` // 30, 90, 180, 365
	NextRunAt      time.Time  `json:"next_run_at"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	Enabled        bool       `json:"enabled"`
	ReviewerUserID string     `json:"reviewer_user_id"`
	CreatedAt      time.Time  `json:"created_at"`
}

// reviewScheduleRepo manages review_schedules in PostgreSQL.
type reviewScheduleRepo struct {
	pool *pgxpool.Pool
}

func newReviewScheduleRepo(pool *pgxpool.Pool) *reviewScheduleRepo {
	return &reviewScheduleRepo{pool: pool}
}

// NewReviewScheduleRepo is the exported constructor.
func NewReviewScheduleRepo(pool *pgxpool.Pool) *reviewScheduleRepo {
	return newReviewScheduleRepo(pool)
}

func (r *reviewScheduleRepo) EnsureSchema(ctx context.Context) error {
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS review_schedules (
			id               TEXT PRIMARY KEY,
			tenant_id        UUID NOT NULL,
			scope_type       TEXT NOT NULL DEFAULT 'user',
			scope_id         TEXT NOT NULL,
			frequency_days   INTEGER NOT NULL DEFAULT 90,
			next_run_at      TIMESTAMPTZ NOT NULL,
			last_run_at      TIMESTAMPTZ,
			enabled          BOOLEAN NOT NULL DEFAULT true,
			reviewer_user_id UUID,
			created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_review_sched_tenant ON review_schedules(tenant_id);
		CREATE INDEX IF NOT EXISTS idx_review_sched_next ON review_schedules(next_run_at) WHERE enabled = true;
	`)
	return err
}

func (r *reviewScheduleRepo) Create(ctx context.Context, s *ReviewSchedule) error {
	if s.ID == "" {
		s.ID = "sch-" + uuid.New().String()[:8]
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	if s.NextRunAt.IsZero() {
		s.NextRunAt = s.CreatedAt.Add(time.Duration(s.FrequencyDays) * 24 * time.Hour)
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO review_schedules (id, tenant_id, scope_type, scope_id, frequency_days, next_run_at, enabled, reviewer_user_id, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		s.ID, s.TenantID, s.ScopeType, s.ScopeID, s.FrequencyDays, s.NextRunAt,
		s.Enabled, s.ReviewerUserID, s.CreatedAt)
	return err
}

func (r *reviewScheduleRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*ReviewSchedule, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT id, tenant_id::text, scope_type, scope_id, frequency_days,
		        next_run_at, last_run_at, enabled,
		        COALESCE(reviewer_user_id::text, ''), created_at
		 FROM review_schedules WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*ReviewSchedule
	for rows.Next() {
		s := &ReviewSchedule{}
		if err := rows.Scan(&s.ID, &s.TenantID, &s.ScopeType, &s.ScopeID,
			&s.FrequencyDays, &s.NextRunAt, &s.LastRunAt, &s.Enabled,
			&s.ReviewerUserID, &s.CreatedAt); err != nil {
			continue
		}
		result = append(result, s)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *reviewScheduleRepo) Update(ctx context.Context, s *ReviewSchedule) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE review_schedules SET
		   scope_type = $2, scope_id = $3, frequency_days = $4,
		   next_run_at = $5, enabled = $6, reviewer_user_id = $7
		 WHERE id = $1 AND tenant_id = $8`,
		s.ID, s.ScopeType, s.ScopeID, s.FrequencyDays, s.NextRunAt, s.Enabled, s.ReviewerUserID, s.TenantID)
	return err
}

func (r *reviewScheduleRepo) Delete(ctx context.Context, id, tenantID string) error {
	ct, err := r.pool.Exec(ctx, `DELETE FROM review_schedules WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return err
	}
	// (#363 R171) 0 rows affected used to return nil -> handler 204 - the
	// service-wide semantics for deleting a MISSING resource is 404
	// (tenants), not a silent no-op success.
	if ct.RowsAffected() == 0 {
		return ggiderrors.NotFound("review schedule", id)
	}
	return nil
}

// ListDue returns all enabled schedules whose next_run_at has passed.
func (r *reviewScheduleRepo) ListDue(ctx context.Context, now time.Time) ([]*ReviewSchedule, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT id, tenant_id::text, scope_type, scope_id, frequency_days,
		        next_run_at, last_run_at, enabled,
		        COALESCE(reviewer_user_id::text, ''), created_at
		 FROM review_schedules WHERE enabled = true AND next_run_at <= $1
		 ORDER BY next_run_at ASC LIMIT 50`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*ReviewSchedule
	for rows.Next() {
		s := &ReviewSchedule{}
		if err := rows.Scan(&s.ID, &s.TenantID, &s.ScopeType, &s.ScopeID,
			&s.FrequencyDays, &s.NextRunAt, &s.LastRunAt, &s.Enabled,
			&s.ReviewerUserID, &s.CreatedAt); err != nil {
			continue
		}
		result = append(result, s)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// MarkRun updates last_run_at and advances next_run_at after campaign creation.
// (#573 E1 R328) the caller (RunDueSchedules loop) holds the schedule row
// and passes its tenant explicitly (was a same-row tautological subquery).
func (r *reviewScheduleRepo) MarkRun(ctx context.Context, id string, tenantID string, frequencyDays int) error {
	now := time.Now().UTC()
	nextRun := now.Add(time.Duration(frequencyDays) * 24 * time.Hour)
	// tenant_id is UUID, the schedule row carries it as text - explicit cast.
	_, err := r.pool.Exec(ctx,
		`UPDATE review_schedules SET last_run_at = $2, next_run_at = $3 WHERE id = $1 AND tenant_id = $4::uuid`,
		id, now, nextRun, tenantID)
	return err
}

// RunDueSchedules checks all due schedules and creates review campaigns.
// RunDueSchedules checks all due schedules and creates review campaigns via
// the createCampaign callback, then advances the schedule window. It returns
// the number of campaigns created and the number of failed schedules
// (aggregate - a failed create or MarkRun no longer silently vanishes).
//
// (#298 R122) the previous body logged "auto-creating access review campaign"
// and advanced next_run_at WITHOUT creating anything - every due schedule's
// compliance window was irreversibly burned while the audit trail stayed
// empty and the handler reported {campaigns_created: N}. Campaign creation
// now happens for real (callback wired in reviewSchedRun against the
// review_campaigns_store) and a failed create SKIPS MarkRun so the window
// is only consumed when a campaign actually exists.
func (r *reviewScheduleRepo) RunDueSchedules(ctx context.Context, createCampaign func(ctx context.Context, s *ReviewSchedule) error) (created int, failed int, err error) {
	now := time.Now().UTC()
	due, err := r.ListDue(ctx, now)
	if err != nil {
		return 0, 0, err
	}

	for _, s := range due {
		if createCampaign == nil {
			// No campaign wiring: honest failure - do NOT burn the window.
			slog.Error("review schedule run: no campaign creator wired - schedule window NOT consumed",
				"schedule_id", s.ID)
			failed++
			continue
		}
		if cerr := createCampaign(ctx, s); cerr != nil {
			slog.Error("review schedule run: campaign creation failed - window not consumed",
				"schedule_id", s.ID, "error", cerr)
			failed++
			continue
		}
		// Campaign exists - now (and only now) mark the schedule as run.
		if merr := r.MarkRun(ctx, s.ID, s.TenantID, s.FrequencyDays); merr != nil {
			slog.Error("review schedule run: campaign created but MarkRun failed",
				"schedule_id", s.ID, "error", merr)
			failed++
			continue
		}
		created++
	}

	slog.Info("review schedule run completed", "due", len(due), "created", created, "failed", failed)
	return created, failed, nil
}

// validateSchedule validates schedule fields.
func validateSchedule(s *ReviewSchedule) error {
	validFreqs := map[int]bool{30: true, 90: true, 180: true, 365: true}
	if !validFreqs[s.FrequencyDays] {
		return fmt.Errorf("frequency_days must be 30, 90, 180, or 365")
	}
	if s.ScopeID == "" {
		return fmt.Errorf("scope_id is required")
	}
	if s.ScopeType == "" {
		return fmt.Errorf("scope_type is required")
	}
	return nil
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleReviewSchedules(w http.ResponseWriter, r *http.Request) {
	// (#295 R120) access-review schedules are the compliance control
	// surface - create/update/delete by any tenant user would allow
	// reviewer reassignment and schedule destruction.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/identity/review-schedules")
	path = strings.TrimPrefix(path, "/")

	if path == "" || path == "/" {
		switch r.Method {
		case http.MethodGet:
			h.reviewSchedList(w, r)
		case http.MethodPost:
			h.reviewSchedCreate(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	if path == "run" {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.reviewSchedRun(w, r)
		return
	}

	scheduleID := path
	switch r.Method {
	case http.MethodPut:
		h.reviewSchedUpdate(w, r, scheduleID)
	case http.MethodDelete:
		h.reviewSchedDelete(w, r, scheduleID)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) reviewSchedList(w http.ResponseWriter, r *http.Request) {
	if h.reviewSchedRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"schedules": []any{}, "count": 0})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	schedules, err := h.reviewSchedRepo.List(r.Context(), tc.TenantID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list schedules")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"schedules": schedules,
		"count":     len(schedules),
	})
}

func (h *HTTPHandler) reviewSchedCreate(w http.ResponseWriter, r *http.Request) {
	if h.reviewSchedRepo == nil {
		// (#518-family R33) write endpoints fail honestly: a 200 with a
		// list-shaped empty body fabricated persistence success.
		writeJSONError(w, http.StatusServiceUnavailable, "review scheduling not configured")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	var s ReviewSchedule
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s.TenantID = tc.TenantID.String()
	if err := validateSchedule(&s); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid schedule configuration")
		return
	}
	if err := h.reviewSchedRepo.Create(r.Context(), &s); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create schedule")
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (h *HTTPHandler) reviewSchedUpdate(w http.ResponseWriter, r *http.Request, id string) {
	if h.reviewSchedRepo == nil {
		// (#518-family R33) write endpoints fail honestly.
		writeJSONError(w, http.StatusServiceUnavailable, "review scheduling not configured")
		return
	}
	var s ReviewSchedule
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s.ID = id
	// (#296 R121) IDOR fix mirroring journeyUpdate's #105 R45 rule: the
	// body's tenant_id is NEVER trusted - the UPDATE's WHERE clause was
	// entirely the JSON value, so tenant A's admin could rewrite tenant
	// B's compliance schedule (reviewer reassignment, enabled=false).
	tenantID := h.callerTenantID(r)
	if tenantID == "" || tenantID == uuid.Nil.String() {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	s.TenantID = tenantID
	if err := validateSchedule(&s); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid schedule configuration")
		return
	}
	if err := h.reviewSchedRepo.Update(r.Context(), &s); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (h *HTTPHandler) reviewSchedDelete(w http.ResponseWriter, r *http.Request, id string) {
	if h.reviewSchedRepo == nil {
		// (#518-family R33) write endpoints fail honestly.
		writeJSONError(w, http.StatusServiceUnavailable, "review scheduling not configured")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if err := h.reviewSchedRepo.Delete(r.Context(), id, tc.TenantID.String()); err != nil {
		if ge, ok := ggiderrors.AsGGIDError(err); ok && ge.Code == ggiderrors.ErrNotFound {
			writeJSONError(w, http.StatusNotFound, "schedule not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to delete schedule")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *HTTPHandler) reviewSchedRun(w http.ResponseWriter, r *http.Request) {
	if h.reviewSchedRepo == nil {
		// (#518-family R33) write endpoints fail honestly.
		writeJSONError(w, http.StatusServiceUnavailable, "review scheduling not configured")
		return
	}
	// (#298 R122) real campaign wiring: mirror the POST /access-review-campaigns
	// creation shape against the review_campaigns_store.
	createCampaign := func(ctx context.Context, s *ReviewSchedule) error {
		if h.identityPolicyMap == nil {
			return fmt.Errorf("identity policy map not wired")
		}
		tc, terr := ggidtenant.FromContext(ctx)
		if terr != nil || tc.TenantID == uuid.Nil {
			return fmt.Errorf("tenant context required")
		}
		camp := AccessReviewCampaign{
			CampaignID:   uuid.New().String(),
			CampaignName: fmt.Sprintf("Scheduled access review - %s %s", s.ScopeType, s.ScopeID),
			Scope:        s.ScopeType,
			Reviewers:    []string{s.ReviewerUserID},
			Deadline:     time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02"),
			Status:       "active",
			CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
		data := map[string]any{
			"campaign_name": camp.CampaignName, "scope": camp.Scope,
			"reviewers": camp.Reviewers, "deadline": camp.Deadline,
			"status": camp.Status, "created_at": camp.CreatedAt,
			"schedule_id": s.ID, "schedule_frequency_days": s.FrequencyDays,
		}
		return h.identityPolicyMap.StoreWithTenant(ctx, "review_campaigns_store", camp.CampaignID, tc.TenantID, data)
	}
	created, failed, err := h.reviewSchedRepo.RunDueSchedules(r.Context(), createCampaign)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "run failed")
		return
	}
	status := "completed"
	if failed > 0 {
		status = "completed_with_errors"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            status,
		"campaigns_created": created,
		"schedules_failed":  failed,
	})
}
