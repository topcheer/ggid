package server

import (
	"context"
	"database/sql"
	"encoding/json"
	stderrors "errors"
	"fmt"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"
)

// JourneyDefinition represents an identity orchestration journey.
type JourneyDefinition struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Definition  string    `json:"definition"` // YAML JDL
	Status      string    `json:"status"`     // draft, active, archived
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// JDL represents parsed Journey Definition Language YAML.
type JDL struct {
	Steps []JDLStep `yaml:"steps"`
}

type JDLStep struct {
	ID        string         `yaml:"id"`
	Name      string         `yaml:"name"`
	Action    string         `yaml:"action"`    // assign_role, revoke_access, notify, etc.
	Condition string         `yaml:"condition"` // CEL-like expression (e.g., "user.department == 'eng'")
	Params    map[string]any `yaml:"params"`
}

// JourneyDryRunResult is the output of a dry-run simulation.
type JourneyDryRunResult struct {
	JourneyID string       `json:"journey_id"`
	Success   bool         `json:"success"`
	Steps     []DryRunStep `json:"steps"`
	Errors    []string     `json:"errors,omitempty"`
}

type DryRunStep struct {
	Step    string `json:"step"`
	Name    string `json:"name"`
	Action  string `json:"action"`
	Result  string `json:"result"` // success, skipped, error
	Message string `json:"message,omitempty"`
}

// journeyRepo manages journey persistence in PostgreSQL.
type journeyRepo struct {
	pool *pgxpool.Pool
}

func newJourneyRepo(pool *pgxpool.Pool) *journeyRepo {
	return &journeyRepo{pool: pool}
}

func (r *journeyRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS journeys (
			id          TEXT PRIMARY KEY,
			tenant_id   UUID NOT NULL,
			name        TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			definition  TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'draft',
			created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_journeys_tenant ON journeys (tenant_id, status);
	`)
	return err
}

func (r *journeyRepo) Create(ctx context.Context, j *JourneyDefinition) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO journeys (id, tenant_id, name, description, definition, status, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`,
		j.ID, j.TenantID, j.Name, j.Description, j.Definition, j.Status, j.CreatedAt)
	return err
}

// errJourneyNotFound (#851 R58): the ONLY not-found signal - Get used to
// fold every Scan failure (conn drop, ctx timeout, type mismatch) into
// "not found", so infra faults surfaced as 404s with zero 5xx signal.
var errJourneyNotFound = stderrors.New("journey not found")

func (r *journeyRepo) Get(ctx context.Context, id, tenantID string) (*JourneyDefinition, error) {
	if r.pool == nil {
		return nil, errJourneyNotFound
	}
	row := r.pool.QueryRow(ctx,
		`SELECT id, tenant_id::text, name, description, definition, status, created_at, updated_at FROM journeys WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	var j JourneyDefinition
	if err := row.Scan(&j.ID, &j.TenantID, &j.Name, &j.Description, &j.Definition, &j.Status, &j.CreatedAt, &j.UpdatedAt); err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, errJourneyNotFound
		}
		// (#851 R58) real read failures must stay 5xx-visible, not folded
		// into a phantom 404.
		return nil, fmt.Errorf("journey get: %w", err)
	}
	return &j, nil
}

func (r *journeyRepo) List(ctx context.Context, tenantID, status string) ([]*JourneyDefinition, error) {
	if r.pool == nil {
		return []*JourneyDefinition{}, nil
	}
	q := `SELECT id, tenant_id::text, name, description, definition, status, created_at, updated_at FROM journeys WHERE tenant_id = $1`
	args := []any{tenantID}
	if status != "" {
		q += ` AND status = $2`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC LIMIT 100`
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*JourneyDefinition
	for rows.Next() {
		var j JourneyDefinition
		if err := rows.Scan(&j.ID, &j.TenantID, &j.Name, &j.Description, &j.Definition, &j.Status, &j.CreatedAt, &j.UpdatedAt); err != nil {
			// (#851 R58) a dropped row silently under-reports journeys;
			// fail the list instead of hiding the corruption (#587
			// precedent - the consumer already maps this to a logged 500).
			return nil, fmt.Errorf("journey list scan: %w", err)
		}
		result = append(result, &j)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *journeyRepo) Update(ctx context.Context, j *JourneyDefinition) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`UPDATE journeys SET name=$3, description=$4, definition=$5, status=$6, updated_at=now() WHERE id=$1 AND tenant_id=$2`,
		j.ID, j.TenantID, j.Name, j.Description, j.Definition, j.Status)
	return err
}

func (r *journeyRepo) Delete(ctx context.Context, id, tenantID string) error {
	if r.pool == nil {
		return nil
	}
	ct, err := r.pool.Exec(ctx, `DELETE FROM journeys WHERE id=$1 AND tenant_id=$2`, id, tenantID)
	if err != nil {
		return err
	}
	// (#363 R171) match tenants' 404-on-missing semantics (was silent 204).
	if ct.RowsAffected() == 0 {
		return ggiderrors.NotFound("journey", id)
	}
	return nil
}

// callerTenantID returns the verified caller's tenant ("" when absent).
// (#105 R45) all journey record access is scoped by this value.
func (h *HTTPHandler) callerTenantID(r *http.Request) string {
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		return ""
	}
	return tc.TenantID.String()
}

// handleJourneys routes Journey Definition CRUD + dry-run.
func (h *HTTPHandler) handleJourneys(w http.ResponseWriter, r *http.Request) {
	// (#295 R120) journey definitions shape tenant onboarding -
	// writes are admin-only.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	path := r.URL.Path

	if strings.HasSuffix(path, "/dry-run") {
		parts := strings.Split(strings.TrimSuffix(path, "/dry-run"), "/")
		id := parts[len(parts)-1]
		h.journeyDryRun(w, r, id)
		return
	}

	if path == "/api/v1/identity/journeys" || strings.HasSuffix(path, "/journeys") {
		switch r.Method {
		case http.MethodGet:
			h.journeyList(w, r)
		case http.MethodPost:
			h.journeyCreate(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	parts := strings.Split(path, "/")
	if len(parts) >= 5 {
		id := parts[len(parts)-1]
		switch r.Method {
		case http.MethodGet:
			h.journeyGet(w, r, id)
		case http.MethodPut:
			h.journeyUpdate(w, r, id)
		case http.MethodDelete:
			h.journeyDelete(w, r, id)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (h *HTTPHandler) journeyCreate(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	var j JourneyDefinition
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if j.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "name required")
		return
	}
	j.ID = uuid.New().String()
	// (#105 R46) symmetric with Get/Update/Delete: never trust the body's
	// tenant - require the verified context and stamp from it.
	if tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	j.TenantID = tc.TenantID.String()
	if j.Status == "" {
		j.Status = "draft"
	}
	// (#476 R267) create arm now mirrors the same-file PUT whitelist
	// (R203): a bogus status persisted via create is invisible to the
	// list filter (AND status = $2) forever.
	switch j.Status {
	case "draft", "active", "archived":
	default:
		writeJSONError(w, http.StatusBadRequest, "status must be draft, active, or archived") // (#618 R41) nested canon, mirrors PUT arm
		return
	}
	j.CreatedAt = time.Now()
	j.UpdatedAt = j.CreatedAt
	if h.journeyRepo != nil {
		if err := h.journeyRepo.Create(r.Context(), &j); err != nil {
			slog.Error("journey create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed to create journey")
			return
		}
	}
	writeJSON(w, http.StatusCreated, j)
}

func (h *HTTPHandler) journeyList(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	status := r.URL.Query().Get("status")
	var journeys []*JourneyDefinition
	if h.journeyRepo != nil && tc != nil {
		var err error
		journeys, err = h.journeyRepo.List(r.Context(), tc.TenantID.String(), status)
		if err != nil {
			slog.Error("journey list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed to list")
			return
		}
	}
	if journeys == nil {
		journeys = []*JourneyDefinition{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"journeys": journeys, "total": len(journeys)})
}

func (h *HTTPHandler) journeyGet(w http.ResponseWriter, r *http.Request, id string) {
	// (#105 R45) IDOR fix: all record access is tenant-scoped.
	tenantID := h.callerTenantID(r)
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	var j *JourneyDefinition
	if h.journeyRepo != nil {
		var err error
		j, err = h.journeyRepo.Get(r.Context(), id, tenantID)
		if err != nil {
			if stderrors.Is(err, errJourneyNotFound) {
				writeJSONError(w, http.StatusNotFound, "journey not found")
			} else {
				writeJSONError(w, http.StatusInternalServerError, "failed to load journey")
			}
			return
		}
	}
	if j == nil {
		writeJSONError(w, http.StatusNotFound, "journey not found")
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *HTTPHandler) journeyUpdate(w http.ResponseWriter, r *http.Request, id string) {
	var update JourneyDefinition
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	// (#395 R203) mirror the create arm's validation: the PUT used to
	// decode the whole JourneyDefinition with zero checks, so a partial
	// body like {"name":"x"} silently zero-overwrote description/
	// definition and stored an empty status that the list filter
	// (AND status = $2) could never match again.
	if update.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "name required")
		return
	}
	switch update.Status {
	case "":
		update.Status = "draft" // same default as create
	case "draft", "active", "archived":
	default:
		writeJSONError(w, http.StatusBadRequest, "status must be draft, active, or archived")
		return
	}
	update.ID = id
	// (#105 R45) IDOR fix: update is tenant-scoped; body TenantID is never
	// trusted (rows outside the caller's tenant are simply not matched).
	tenantID := h.callerTenantID(r)
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	update.TenantID = tenantID
	if h.journeyRepo != nil {
		if err := h.journeyRepo.Update(r.Context(), &update); err != nil {
			slog.Error("journey update failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed to update")
			return
		}
	}
	writeJSON(w, http.StatusOK, update)
}

func (h *HTTPHandler) journeyDelete(w http.ResponseWriter, r *http.Request, id string) {
	// (#105 R45) IDOR fix: delete is tenant-scoped (and its error is
	// propagated instead of a silent 204 - R44 sa-78 backlog).
	tenantID := h.callerTenantID(r)
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if h.journeyRepo != nil {
		if err := h.journeyRepo.Delete(r.Context(), id, tenantID); err != nil {
			if ge, ok := ggiderrors.AsGGIDError(err); ok && ge.Code == ggiderrors.ErrNotFound {
				writeJSONError(w, http.StatusNotFound, "journey not found")
				return
			}
			slog.Error("journey delete failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed to delete")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// journeyDryRun parses JDL YAML and simulates step execution.
func (h *HTTPHandler) journeyDryRun(w http.ResponseWriter, r *http.Request, id string) {
	var j *JourneyDefinition
	if h.journeyRepo != nil {
		var err error
		j, err = h.journeyRepo.Get(r.Context(), id, h.callerTenantID(r))
		if err != nil {
			if stderrors.Is(err, errJourneyNotFound) {
				writeJSONError(w, http.StatusNotFound, "journey not found")
			} else {
				writeJSONError(w, http.StatusInternalServerError, "failed to load journey")
			}
			return
		}
		if j == nil {
			writeJSONError(w, http.StatusNotFound, "journey not found")
			return
		}
	}
	if j == nil {
		writeJSONError(w, http.StatusNotFound, "journey not found")
		return
	}

	result := JourneyDryRunResult{JourneyID: id, Steps: []DryRunStep{}}

	// Parse YAML definition.
	var jdl JDL
	if j.Definition == "" {
		result.Success = false
		result.Errors = []string{"no JDL definition provided"}
		writeJSON(w, http.StatusOK, result)
		return
	}
	if err := yaml.Unmarshal([]byte(j.Definition), &jdl); err != nil {
		result.Success = false
		result.Errors = []string{fmt.Sprintf("YAML parse error: %v", err)}
		writeJSON(w, http.StatusOK, result)
		return
	}

	// Simulate each step.
	result.Success = true
	for _, step := range jdl.Steps {
		ds := DryRunStep{
			Step:   step.ID,
			Name:   step.Name,
			Action: step.Action,
			Result: "success",
		}

		// Evaluate condition (simplified CEL-like: key == value).
		if step.Condition != "" {
			if !evaluateJDLCondition(step.Condition, r.URL.Query()) {
				ds.Result = "skipped"
				ds.Message = fmt.Sprintf("condition not met: %s", step.Condition)
			}
		}

		// Validate action type.
		validActions := map[string]bool{
			"assign_role": true, "revoke_access": true, "notify": true,
			"create_account": true, "disable_account": true,
		}
		if !validActions[step.Action] {
			ds.Result = "error"
			ds.Message = fmt.Sprintf("unknown action: %s", step.Action)
			result.Success = false
		} else if ds.Message == "" {
			ds.Message = fmt.Sprintf("would execute %s", step.Action)
		}

		result.Steps = append(result.Steps, ds)
	}

	writeJSON(w, http.StatusOK, result)
}

// evaluateJDLCondition evaluates a simple CEL-like expression.
// Supports: key == 'value' or key == value
func evaluateJDLCondition(expr string, params interface{ Get(string) string }) bool {
	// Parse "key == 'value'" pattern.
	parts := strings.SplitN(expr, "==", 2)
	if len(parts) != 2 {
		return true // can't parse → assume true
	}
	key := strings.TrimSpace(parts[0])
	val := strings.TrimSpace(parts[1])
	val = strings.Trim(val, "'\"")
	// Check against query params (dry-run context).
	actual := params.Get(key)
	return actual == val
}

// SetJourneyRepo injects the journey repository.
func (h *HTTPHandler) SetJourneyRepo(repo *journeyRepo) {
	h.journeyRepo = repo
}

// suppress unused
var _ = sql.ErrNoRows
