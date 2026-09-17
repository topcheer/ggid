package httpserver

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// GET/POST /api/v1/policy/access-certification/campaigns
// Uses policyMap for DB-backed campaign persistence.
func (s *HTTPServer) handleAccessCertificationCampaigns(w http.ResponseWriter, r *http.Request) {
	// (#818 R45) #815 gated the sibling auto-assign/campaigns trio but
	// missed this handler: POST persisted an arbitrary schemaless
	// map[string]any with zero gates. Same admin gate, and the write is now
	// a whitelisted struct instead of raw passthrough.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method == http.MethodGet {
		var campaigns []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "access_cert_campaigns")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			campaigns = rows
		}
		if campaigns == nil {
			campaigns = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"campaigns": campaigns, "count": len(campaigns)})
		return
	}
	if r.Method == http.MethodPost {
		// (#818 R45) raw map[string]any passthrough (any field, any depth,
		// any length) replaced with a whitelisted typed payload; only these
		// fields reach the store.
		var req struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Reviewer    string `json:"reviewer"`
			Scope       string `json:"scope"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "name required")
			return
		}
		for _, s := range []string{req.Name, req.Description, req.Reviewer, req.Scope} {
			if len(s) > 256 {
				writeJSONError(w, http.StatusBadRequest, "field exceeds 256 characters")
				return
			}
		}
		id := uuid.New().String()
		data := map[string]any{
			"id": id, "name": req.Name, "description": req.Description,
			"reviewer": req.Reviewer, "scope": req.Scope,
			"status": "created", "created_at": time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "access_cert_campaigns", id, data)
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, req)
		return
	}
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// GET/POST /api/v1/policy/access-request/
// Uses policyMap for DB-backed access request persistence.
func (s *HTTPServer) handleAccessRequestCRUD(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var requests []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_access_requests")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			requests = rows
		}
		if requests == nil {
			requests = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"my_requests": requests, "approval_queue": requests, "count": len(requests)})
	case http.MethodPost:
		var req struct {
			TargetRole    string `json:"target_role"`
			Justification string `json:"justification"`
			DurationDays  int    `json:"duration_days"`
			Approver      string `json:"approver"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		id := uuid.New().String()
		// (#818 R45) duration_days was unvalidated straight into the store
		// (negative/zero/MaxInt all persisted); sibling canon: consentGrant
		// expires_at got a 24h bound (#87 R39). Clamp 1-365 and cap the three
		// free-text fields at 256.
		if req.DurationDays < 1 || req.DurationDays > 365 {
			writeJSONError(w, http.StatusBadRequest, "duration_days must be 1-365")
			return
		}
		if len(req.TargetRole) > 256 || len(req.Justification) > 256 || len(req.Approver) > 256 {
			writeJSONError(w, http.StatusBadRequest, "field exceeds 256 characters")
			return
		}
		data := map[string]any{
			"id": id, "target_role": req.TargetRole, "justification": req.Justification,
			"duration_days": req.DurationDays, "approver": req.Approver,
			"status": "pending", "created_at": time.Now().UTC(),
		}
		if s.policyMap != nil {
			storeErr := s.policyMap.Store(r.Context(), "policy_access_requests", id, data)
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, data)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// POST /api/v1/policy/as-code/import
// Persists imported policy to policyMap.
func (s *HTTPServer) handlePolicyAsCodeImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#837 R52) fourth batch of the #815-family escape: these three
	// mutation endpoints persisted attacker-controlled policy data with NO
	// admin-scope gate (any authenticated tenant member could write). The
	// stores currently have zero readers, so this is latent - the gate
	// lands BEFORE any consumer goes live.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	var req struct {
		YAML string `json:"yaml"`
		Name string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	id := uuid.New().String()
	data := map[string]any{
		"id": id, "name": req.Name, "yaml": req.YAML,
		"status": "imported", "imported_at": time.Now().UTC(),
	}
	if s.policyMap != nil {
		storeErr := s.policyMap.Store(r.Context(), "policy_as_code", id, data)
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, data)
}

// GET /api/v1/policy/auto-assignment/campaigns
// Reads from policyMap auto_assignments_store.
func (s *HTTPServer) handleAutoAssignmentCampaigns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var assignments []map[string]any
	// (#815 R44) full cross-tenant dump with zero gates: rows are written by
	// the un-tenanted auto-assign store, so any caller could enumerate other
	// tenants' campaign reviewer assignments. Same admin gate as the writer.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if s.policyMap != nil {
		rows, err := s.policyMap.List(r.Context(), "auto_assignments_store")
		if err != nil {
			// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load records")
			return
		}
		assignments = rows
	}
	if assignments == nil {
		assignments = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": assignments, "count": len(assignments)})
}

// POST /api/v1/policy/privileged-access/batch-revoke
// Records revocation in policyMap.
func (s *HTTPServer) handlePrivilegedAccessBatchRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		AccountIDs []string `json:"account_ids"`
		Reason     string   `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// (#787 E1 R33) this handler never revoked anything: it counted the
	// REQUEST ids as "revoked: N, status: completed" and stored a record
	// nothing reads (priv_access_revocations has zero consumers repo-wide).
	// Fabricated write-success on an incident-response path - honest 501
	// until a real revocation mechanism exists.
	_ = req
	writeJSONError(w, http.StatusNotImplemented, "privileged-access batch revocation is not implemented; no revocation mechanism exists")
}

// GET /api/v1/policy/recommendations/
// Computes real recommendations from role service data.
func (s *HTTPServer) handlePolicyRecommendations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Query real roles to compute recommendations.
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2 R33) swallowed error read DB outage as "no recommendations"
		slog.Error("policy recommendations: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	// (#191 R75) one batched query instead of 2-per-role (~1001 sequential
	// roundtrips for a 500-role sweep).
	permsByRole, err := s.roleSvc.GetPermissionsForRoles(r.Context(), allRoles)
	if err != nil {
		slog.Error("policy recommendations: permissions fetch failed", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	recommendations := []map[string]any{}
	// Detect roles with zero permissions (candidates for cleanup).
	for _, role := range allRoles {
		perms := permsByRole[role.ID]
		if len(perms) == 0 {
			recommendations = append(recommendations, map[string]any{
				"id":                   uuid.New().String(),
				"type":                 "cleanup",
				"affected_policies":    []string{role.ID.String()},
				"reason":               "Role has zero permissions assigned",
				"risk_reduction_score": 20,
				"confidence":           0.90,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"recommendations": recommendations, "count": len(recommendations)})
}

// GET /api/v1/policy/risk-score/summary
// Computes real summary from role service data.
func (s *HTTPServer) handleRiskScoreSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2 R33) DB outage must not read as "zero risk"
		slog.Error("risk-score summary: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	totalRoles := len(allRoles)
	// Simple risk model: more roles = higher aggregate risk.
	highRisk := 0
	mediumRisk := 0
	lowRisk := 0
	permsByRole, err := s.roleSvc.GetPermissionsForRoles(r.Context(), allRoles)
	if err != nil {
		slog.Error("risk-score summary: permissions fetch failed", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	for _, role := range allRoles {
		perms := permsByRole[role.ID]
		switch {
		case len(perms) > 10:
			highRisk++
		case len(perms) > 3:
			mediumRisk++
		default:
			lowRisk++
		}
	}
	avgScore := 0
	if totalRoles > 0 {
		avgScore = (highRisk*80 + mediumRisk*40 + lowRisk*10) / totalRoles
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"avg_score":   avgScore,
		"high_risk":   highRisk,
		"medium_risk": mediumRisk,
		"low_risk":    lowRisk,
		"total_roles": totalRoles,
		"trend":       "stable",
	})
}

// GET /api/v1/policy/risk-score/users
// Returns empty list (no user-risk store yet — honest empty state, not fake data).
func (s *HTTPServer) handleRiskScoreUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": []map[string]any{}, "count": 0})
}

// POST /api/v1/policy/risk-score/recalculate
// Records recalculation event in policyMap.
func (s *HTTPServer) handleRiskScoreRecalculate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2 R33) never report completed from a failed load
		slog.Error("risk-score recalculate: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	id := uuid.New().String()
	data := map[string]any{
		"id": id, "status": "completed", "recalculated": len(allRoles),
		"recalculated_at": time.Now().UTC(),
	}
	if s.policyMap != nil {
		storeErr := s.policyMap.Store(r.Context(), "risk_recalc_logs", id, data)
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, data)
}

// POST /api/v1/policy/role-mining/analysis
// Analyzes real roles for consolidation candidates.
func (s *HTTPServer) handleRoleMiningAnalysis(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2 R33)
		slog.Error("role-mining analysis: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	// Find roles with identical permission sets.
	permsByRole, err := s.roleSvc.GetPermissionsForRoles(r.Context(), allRoles)
	if err != nil {
		slog.Error("role-mining analysis: permissions fetch failed", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	permSets := map[string][]map[string]any{}
	for _, role := range allRoles {
		perms := permsByRole[role.ID]
		hash := ""
		permKeys := []string{}
		for _, p := range perms {
			hash += p.Key + ","
			permKeys = append(permKeys, p.Key)
		}
		permSets[hash] = append(permSets[hash], map[string]any{
			"name": role.Name, "permissions": permKeys, "role_id": role.ID.String(),
		})
	}
	candidates := []map[string]any{}
	for _, roles := range permSets {
		if len(roles) > 1 {
			roles[0]["confidence"] = 0.88
			roles[0]["user_count"] = len(roles)
			candidates = append(candidates, roles[0])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"analysis_id": uuid.New().String(), "candidates": candidates, "candidate_count": len(candidates),
	})
}

// POST /api/v1/policy/role-mining/apply
// Records applied role mining result.
func (s *HTTPServer) handleRoleMiningApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#837 R52) fourth batch of the #815-family escape: these three
	// mutation endpoints persisted attacker-controlled policy data with NO
	// admin-scope gate (any authenticated tenant member could write). The
	// stores currently have zero readers, so this is latent - the gate
	// lands BEFORE any consumer goes live.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	var req struct {
		AnalysisID string `json:"analysis_id"`
		RoleName   string `json:"role_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	id := uuid.New().String()
	data := map[string]any{
		"id": id, "status": "applied", "role": req.RoleName,
		"analysis_id": req.AnalysisID, "applied_at": time.Now().UTC(),
	}
	if s.policyMap != nil {
		storeErr := s.policyMap.Store(r.Context(), "role_mining_applied", id, data)
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, data)
}

// GET /api/v1/policy/roles/hierarchy
// Builds real hierarchy from role service parent relationships.
func (s *HTTPServer) handleRolesHierarchy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2 R33)
		slog.Error("roles hierarchy: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	permsByRole, err := s.roleSvc.GetPermissionsForRoles(r.Context(), allRoles)
	if err != nil {
		slog.Error("roles hierarchy: permissions fetch failed", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	hierarchy := []map[string]any{}
	for _, role := range allRoles {
		perms := permsByRole[role.ID]
		permKeys := []string{}
		for _, p := range perms {
			permKeys = append(permKeys, p.Key)
		}
		parentID := ""
		if role.ParentRoleID != nil {
			parentID = role.ParentRoleID.String()
		}
		hierarchy = append(hierarchy, map[string]any{
			"id":          role.ID.String(),
			"name":        role.Name,
			"permissions": permKeys,
			"parent_id":   parentID,
			"user_count":  0, // populated when user-role service is available
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"hierarchy": hierarchy, "count": len(hierarchy)})
}

// GET /api/v1/policy/roles/inheritance
// Returns real inheritance chains from role service.
func (s *HTTPServer) handleRolesInheritance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	allRoles, err := s.roleSvc.ListRoles(r.Context(), uuid.Nil, 1, 500)
	if err != nil { // (#787 E2-residual R33)
		slog.Error("role inheritance chains: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	chains := []map[string]any{}
	for _, role := range allRoles {
		if role.ParentRoleID != nil {
			chains = append(chains, map[string]any{
				"role_id":   role.ID.String(),
				"role_name": role.Name,
				"parent_id": role.ParentRoleID.String(),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"inheritance": chains, "count": len(chains)})
}

// POST /api/v1/policy/sod-matrix/toggle
// Persists SoD matrix toggle to policyMap.
func (s *HTTPServer) handleSoDMatrixToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#837 R52) fourth batch of the #815-family escape: these three
	// mutation endpoints persisted attacker-controlled policy data with NO
	// admin-scope gate (any authenticated tenant member could write). The
	// stores currently have zero readers, so this is latent - the gate
	// lands BEFORE any consumer goes live.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	var req struct {
		RuleID  string `json:"rule_id"`
		Enabled *bool  `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// (#487 R276) empty rule_id minted a random uuid - an orphan row no
	// SoD rule ever references; require it. Absent enabled defaulted to
	// false (control off) - default-on like the create-arms above.
	if req.RuleID == "" {
		writeJSONError(w, http.StatusBadRequest, "rule_id is required")
		return
	}
	data := map[string]any{
		"rule_id": req.RuleID, "enabled": sodEnabledOrDefault(req.Enabled), "toggled_at": time.Now().UTC(),
	}
	if s.policyMap != nil {
		storeErr := s.policyMap.Store(r.Context(), "sod_matrix_toggles", req.RuleID, data)
		if storeErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, data)
}

// GET /api/v1/policy/sod/violations/summary
// Returns honest empty state when no SoD violation store exists.
func (s *HTTPServer) handleSoDViolationsSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total_violations": 0,
		"critical":         0,
		"warning":          0,
		"resolved":         0,
		"unresolved":       0,
	})
}

// GET /api/v1/policy/time-based/rules
// Reads time-based rules from policyMap.
func (s *HTTPServer) handleTimeBasedRules(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var rules []map[string]any
	if s.policyMap != nil {
		rows, err := s.policyMap.List(r.Context(), "time_based_rules")
		if err != nil {
			// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load records")
			return
		}
		rules = rows
	}
	if rules == nil {
		rules = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "count": len(rules)})
}

// sodEnabledOrDefault (#487 R276): absent enabled = default-on (security
// control); explicit false still disables - the earlier literal
// `req.Enabled || true` made explicit-false unreachable.
func sodEnabledOrDefault(v *bool) bool {
	if v == nil {
		return true
	}
	return *v
}
