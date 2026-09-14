package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DLPPolicy defines a Data Loss Prevention rule.
type DLPPolicy struct {
	ID          uuid.UUID      `json:"id"`
	TenantID    uuid.UUID      `json:"tenant_id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Trigger     string         `json:"trigger"` // export, download, share, api_call
	Conditions  map[string]any `json:"conditions"`
	Action      string         `json:"action"` // block, mask, log
	Enabled     bool           `json:"enabled"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// DLPEvent records a DLP enforcement action.
type DLPEvent struct {
	ID                 uuid.UUID  `json:"id"`
	TenantID           uuid.UUID  `json:"tenant_id"`
	PolicyID           *uuid.UUID `json:"policy_id,omitempty"`
	UserID             string     `json:"user_id,omitempty"`
	UserName           string     `json:"user_name,omitempty"`
	Trigger            string     `json:"trigger"`
	ResourceType       string     `json:"resource_type,omitempty"`
	DataClassification string     `json:"data_classification,omitempty"`
	ActionTaken        string     `json:"action_taken"`
	Reason             string     `json:"reason,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

// DLPTestResult is the outcome of a policy simulation.
type DLPTestResult struct {
	Matched            bool   `json:"matched"`
	PolicyID           string `json:"policy_id,omitempty"`
	Action             string `json:"action,omitempty"`
	Reason             string `json:"reason,omitempty"`
	DataClassification string `json:"data_classification,omitempty"`
}

// dlpRepo manages DLP policies + events in PostgreSQL.
type dlpRepo struct {
	pool *pgxpool.Pool
}

func newDLPRepo(pool *pgxpool.Pool) *dlpRepo {
	return &dlpRepo{pool: pool}
}

func (r *dlpRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS dlp_policies (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL, name TEXT NOT NULL, description TEXT DEFAULT '',
			trigger TEXT NOT NULL, conditions JSONB DEFAULT '{}',
			action TEXT NOT NULL DEFAULT 'log', enabled BOOLEAN DEFAULT TRUE,
			created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_dlp_policies_tenant ON dlp_policies(tenant_id, enabled);
		CREATE TABLE IF NOT EXISTS dlp_events (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL, policy_id UUID,
			user_id TEXT, user_name TEXT, trigger TEXT NOT NULL,
			resource_type TEXT, data_classification TEXT,
			action_taken TEXT NOT NULL, reason TEXT,
			created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_dlp_events_tenant ON dlp_events(tenant_id, created_at DESC);
	`)
	return err
}

func (r *dlpRepo) Create(ctx context.Context, p *DLPPolicy) error {
	if r.pool == nil {
		return nil
	}
	if p.ID == uuid.Nil {
		p.ID = uuid.New()
	}
	condJSON, _ := json.Marshal(p.Conditions)
	_, err := r.pool.Exec(ctx, `INSERT INTO dlp_policies (id,tenant_id,name,description,trigger,conditions,action,enabled) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		p.ID, p.TenantID, p.Name, p.Description, p.Trigger, condJSON, p.Action, p.Enabled)
	return err
}

func (r *dlpRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*DLPPolicy, error) {
	if r.pool == nil {
		return []*DLPPolicy{}, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id,name,description,trigger,conditions,action,enabled,created_at,updated_at FROM dlp_policies WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 500`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*DLPPolicy
	for rows.Next() {
		var p DLPPolicy
		var condJSON []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Trigger, &condJSON, &p.Action, &p.Enabled, &p.CreatedAt, &p.UpdatedAt); err != nil {
			continue
		}
		json.Unmarshal(condJSON, &p.Conditions)
		result = append(result, &p)
	}
	return result, rows.Err()
}

func (r *dlpRepo) Update(ctx context.Context, p *DLPPolicy) error {
	if r.pool == nil {
		return nil
	}
	condJSON, _ := json.Marshal(p.Conditions)
	_, err := r.pool.Exec(ctx, `UPDATE dlp_policies SET name=$2,description=$3,trigger=$4,conditions=$5,action=$6,enabled=$7,updated_at=now() WHERE id=$1 AND tenant_id=$8`,
		p.ID, p.Name, p.Description, p.Trigger, condJSON, p.Action, p.Enabled, p.TenantID)
	return err
}

func (r *dlpRepo) Delete(ctx context.Context, id, tenantID uuid.UUID) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM dlp_policies WHERE id=$1 AND tenant_id=$2`, id, tenantID)
	return err
}

func (r *dlpRepo) LogEvent(ctx context.Context, e *DLPEvent) {
	if r.pool == nil {
		return
	}
	if e.ID == uuid.Nil {
		e.ID = uuid.New()
	}
	// (#481 R271) both return values were silently discarded: the dlp_events
	// security audit row could vanish on any DB error behind a 200 from the
	// caller. LogEvent is best-effort by contract (void), but the failure
	// must at least be visible to operators.
	if _, err := r.pool.Exec(ctx, `INSERT INTO dlp_events (id,tenant_id,policy_id,user_id,user_name,trigger,resource_type,data_classification,action_taken,reason) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		e.ID, e.TenantID, e.PolicyID, e.UserID, e.UserName, e.Trigger, e.ResourceType, e.DataClassification, e.ActionTaken, e.Reason); err != nil {
		slog.Warn("dlp event insert failed", "event_id", e.ID, "error", err)
	}
}

func (r *dlpRepo) ListEvents(ctx context.Context, tenantID uuid.UUID, action string) ([]*DLPEvent, error) {
	if r.pool == nil {
		return []*DLPEvent{}, nil
	}
	q := `SELECT id,tenant_id,policy_id,user_id,user_name,trigger,resource_type,data_classification,action_taken,reason,created_at FROM dlp_events WHERE tenant_id=$1`
	args := []any{tenantID}
	if action != "" {
		q += ` AND action_taken=$2`
		args = append(args, action)
	}
	q += ` ORDER BY created_at DESC LIMIT 100`
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*DLPEvent
	for rows.Next() {
		var e DLPEvent
		if err := rows.Scan(&e.ID, &e.TenantID, &e.PolicyID, &e.UserID, &e.UserName, &e.Trigger, &e.ResourceType, &e.DataClassification, &e.ActionTaken, &e.Reason, &e.CreatedAt); err != nil {
			continue
		}
		result = append(result, &e)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// --- DLP Engine ---

// EvaluateDLP checks policies against a request context.
// Returns matched policy + action (block/mask/log) or nil if no match.
func EvaluateDLP(policies []*DLPPolicy, trigger, resourceType, dataClassification, userRole string) *DLPTestResult {
	for _, p := range policies {
		if !p.Enabled || p.Trigger != trigger {
			continue
		}
		// Evaluate conditions.
		if matchesDLPConditions(p.Conditions, dataClassification, userRole) {
			return &DLPTestResult{
				Matched:            true,
				PolicyID:           p.ID.String(),
				Action:             p.Action,
				Reason:             p.Name,
				DataClassification: dataClassification,
			}
		}
	}
	// Default action based on classification (admins bypass defaults).
	// (#462 R258) the bypass literal was bare "admin" - dead vocabulary the
	// gateway never writes (jwt_claims mirrors platform:admin/tenant:admin
	// scopes only), so the intended bypass was unreachable on legit paths
	// (only in-cluster header forgers could hit it) while platform admins
	// were blocked/masked by defaults. Accept the real vocabulary instead;
	// tenant-policy $user.role conditions above are untouched tenant DSL.
	switch dataClassification {
	case "core":
		if userRole == "platform:admin" {
			return &DLPTestResult{Matched: false, Action: "log", DataClassification: "core"}
		}
		return &DLPTestResult{Matched: true, Action: "block", Reason: "core data requires admin", DataClassification: "core"}
	case "important":
		if userRole == "platform:admin" {
			return &DLPTestResult{Matched: false, Action: "log", DataClassification: "important"}
		}
		return &DLPTestResult{Matched: true, Action: "mask", Reason: "important data PII masking", DataClassification: "important"}
	case "general":
		return &DLPTestResult{Matched: false, Action: "log", DataClassification: "general"}
	default:
		// SECURITY (#203 R79): a stored classification the evaluator does
		// not recognize must NOT silently fail open. Values outside the
		// allowlist can only predate this validation (or bypass it) - treat
		// them as the most protective tier and say so.
		return &DLPTestResult{Matched: true, Action: "block", Reason: "unrecognized classification treated as core (fail-closed)", DataClassification: dataClassification}
	}
}

func matchesDLPConditions(conditions map[string]any, classification, userRole string) bool {
	if len(conditions) == 0 {
		return true
	}
	andConds, ok := conditions["and"].([]any)
	if !ok {
		return true
	}
	for _, cond := range andConds {
		condMap, ok := cond.(map[string]any)
		if !ok {
			continue
		}
		for key, expected := range condMap {
			switch key {
			case "$data.classification":
				if fmt.Sprintf("%v", expected) != classification {
					return false
				}
			case "$user.role":
				if expMap, ok := expected.(map[string]any); ok {
					if ne, has := expMap["$ne"]; has && fmt.Sprintf("%v", ne) == userRole {
						return false
					}
				} else if fmt.Sprintf("%v", expected) != userRole {
					return false
				}
			}
		}
	}
	return true
}

// validateDLPPolicy enforces the documented contract on both create and
// update (#471 R264): length caps into TEXT columns with no DB backstop
// (sibling: hr_connector caps name at 128) and Action membership for the
// block/mask/log vocabulary - EvaluateDLP returns Action verbatim as the
// enforcement instruction, so junk values flowed to enforcement.
func validateDLPPolicy(w http.ResponseWriter, p *DLPPolicy) bool {
	if p.Name == "" || p.Trigger == "" {
		writeJSONError(w, http.StatusBadRequest, "name and trigger required")
		return false
	}
	if len(p.Name) > 128 {
		writeJSONError(w, http.StatusBadRequest, "name too long (max 128)")
		return false
	}
	if len(p.Description) > 1024 {
		writeJSONError(w, http.StatusBadRequest, "description too long (max 1024)")
		return false
	}
	if len(p.Trigger) > 2048 {
		writeJSONError(w, http.StatusBadRequest, "trigger too long (max 2048)")
		return false
	}
	if p.Action == "" {
		p.Action = "log"
	}
	switch p.Action {
	case "block", "mask", "log":
	default:
		writeJSONError(w, http.StatusBadRequest, "action must be block, mask, or log")
		return false
	}
	return true
}

// --- API Handlers ---

func (h *HTTPHandler) handleDLP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	tc, _ := ggidtenant.FromContext(r.Context())

	if strings.HasSuffix(path, "/test") {
		h.dlpTestPolicy(w, r)
		return
	}
	if strings.HasSuffix(path, "/events") {
		h.dlpListEvents(w, r)
		return
	}
	if strings.HasSuffix(path, "/heatmap") {
		h.dlpHeatmap(w, r)
		return
	}

	// CRUD on policies
	// (#113 R48) SECURITY: policy mutation is admin-only - DLP
	// block/allow rules are org-wide security controls; previously any
	// authenticated tenant user could rewrite them (same family as the
	// R44-R46 gates: anomaly/DID/JIT).
	if r.Method != http.MethodGet && !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var p DLPPolicy
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		// SECURITY (R10): tenant context mandatory — previously a nil tc
		// silently trusted the body's tenant_id.
		if tc == nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		p.TenantID = tc.TenantID
		if !validateDLPPolicy(w, &p) {
			return
		}
		p.Enabled = true
		if h.dlpPolicyRepo != nil {
			if err := h.dlpPolicyRepo.Create(r.Context(), &p); err != nil {
				slog.Error("dlp policy create failed", "error", err) // (#R199 V1 sa-175 gap)
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		writeJSON(w, http.StatusCreated, p)
	case http.MethodGet:
		var policies []*DLPPolicy
		if h.dlpPolicyRepo != nil && tc != nil {
			var err error
			policies, err = h.dlpPolicyRepo.List(r.Context(), tc.TenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "dlp policy store unavailable")
				return
			}
		}
		if policies == nil {
			policies = []*DLPPolicy{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": policies, "total": len(policies)})
	case http.MethodPut:
		parts := strings.Split(path, "/")
		id, err := uuid.Parse(parts[len(parts)-1])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		var p DLPPolicy
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		p.ID = id
		// (#113 R48) symmetric with POST: nil tenant context must 403,
		// not silently trust the body's tenant_id.
		if tc == nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		p.TenantID = tc.TenantID
		if !validateDLPPolicy(w, &p) {
			return
		}
		if h.dlpPolicyRepo != nil {
			if err := h.dlpPolicyRepo.Update(r.Context(), &p); err != nil {
				slog.Error("dlp policy update failed", "error", err) // (#R199 V1 sa-175 gap)
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		writeJSON(w, http.StatusOK, p)
	case http.MethodDelete:
		parts := strings.Split(path, "/")
		id, err := uuid.Parse(parts[len(parts)-1])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		if tc == nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		if h.dlpPolicyRepo != nil {
			if err := h.dlpPolicyRepo.Delete(r.Context(), id, tc.TenantID); err != nil {
				// (#433 R224) #426-family: a 204 on a failed DELETE leaves
				// the admin believing a leak-prevention policy is gone while
				// it stays enforced (the PUT arm already branched correctly).
				slog.Error("dlp policy delete failed", "error", err, "policy_id", id.String())
				writeJSONError(w, http.StatusInternalServerError, "failed to delete policy")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *HTTPHandler) dlpListEvents(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	action := r.URL.Query().Get("severity")
	if action == "" {
		action = r.URL.Query().Get("action")
	}
	var events []*DLPEvent
	if h.dlpPolicyRepo != nil && tc != nil {
		var err error
		events, err = h.dlpPolicyRepo.ListEvents(r.Context(), tc.TenantID, action)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "dlp event store unavailable")
			return
		}
	}
	if events == nil {
		events = []*DLPEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "total": len(events)})
}

func (h *HTTPHandler) dlpHeatmap(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	_ = tc
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":      []map[string]any{},
		"total":        0,
		"generated_at": time.Now().UTC(),
	})
}

func (h *HTTPHandler) dlpTestPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		UserID       string `json:"user_id"`
		ResourceType string `json:"resource_type"`
		Trigger      string `json:"trigger"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tc, _ := ggidtenant.FromContext(r.Context())
	userRole := r.Header.Get("X-User-Role")

	// Get classification from data governance repo.
	classification := "general"
	if h.dataGovRepo != nil && tc != nil {
		if dc, _ := h.dataGovRepo.LookupClassification(r.Context(), tc.TenantID, "user_attribute", req.ResourceType); dc != nil {
			classification = dc.Classification
		}
	}

	var policies []*DLPPolicy
	if h.dlpPolicyRepo != nil && tc != nil {
		var err error
		policies, err = h.dlpPolicyRepo.List(r.Context(), tc.TenantID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "dlp policy store unavailable")
			return
		}
	}

	result := EvaluateDLP(policies, req.Trigger, req.ResourceType, classification, userRole)

	// Log the test event.
	if h.dlpPolicyRepo != nil && tc != nil && result.Matched {
		var polID *uuid.UUID
		if pid, err := uuid.Parse(result.PolicyID); err == nil {
			polID = &pid
		}
		h.dlpPolicyRepo.LogEvent(r.Context(), &DLPEvent{
			TenantID: tc.TenantID, PolicyID: polID, UserID: req.UserID,
			Trigger: req.Trigger, ResourceType: req.ResourceType,
			DataClassification: classification, ActionTaken: result.Action, Reason: result.Reason,
		})
	}

	writeJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) SetDLPRepo(repo *dlpRepo) {
	h.dlpPolicyRepo = repo
}
