// Package httpserver provides REST API endpoints for the Policy Engine.
// These endpoints allow the Admin Console to manage roles, permissions, and policies
// via HTTP through the API Gateway.
package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/httputil"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// hasRole checks if a specific role exists in a comma-delimited header value
// using exact matching (not substring) to prevent false positives.
func hasRole(rolesHeader, target string) bool {
	for _, r := range strings.Split(rolesHeader, ",") {
		if strings.TrimSpace(r) == target {
			return true
		}
	}
	return false
}

// HTTPServer exposes the Policy Engine as a REST API.
type HTTPServer struct {
	roleSvc        *service.RoleService
	policySvc      *service.PolicyService
	evaluator      *service.Evaluator
	auditPublisher *audit.Publisher
	campaignRepo   *CampaignRepo
	jitRepo        jitRequestStore // (#847 R56) interface seam; prod injects repository.JITRequestRepository via SetJITRepo (jit_handler.go)
	policyMap      *policyMapRepo
	pdpRepo        *pdpRepo
	riskRepo       *riskRepo
	sodRepo        *sodPGRepo
	pool           *pgxpool.Pool
}

// SetPool injects the DB pool for real queries (blast radius, etc).
func (s *HTTPServer) SetPool(pool *pgxpool.Pool) { s.pool = pool }

// NewHTTPServer creates a new Policy Engine HTTP server.
func NewHTTPServer(roleSvc *service.RoleService, policySvc *service.PolicyService, evaluator *service.Evaluator) *HTTPServer {
	s := &HTTPServer{roleSvc: roleSvc, policySvc: policySvc, evaluator: evaluator}
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" {
		if pub, err := audit.NewPublisher(context.Background(), natsURL); err == nil {
			s.auditPublisher = pub
			log.Println("Policy: audit publisher connected to NATS")
		} else {
			log.Printf("Policy: audit publisher disabled (%v)", err)
		}
	}
	return s
}

// RegisterRoutes registers all Policy Engine HTTP routes on the given mux.
func (s *HTTPServer) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/roles", s.handleRoles)
	mux.HandleFunc("/api/v1/roles/", s.handleRolesSubpath) // dispatches role-by-id + permissions
	mux.HandleFunc("/api/v1/permissions", s.handlePermissions)
	mux.HandleFunc("/api/v1/policies", s.handlePolicies)
	mux.HandleFunc("/api/v1/policies/", s.handlePolicyByID)
	mux.HandleFunc("/api/v1/policy-versions", s.handlePolicyVersions)
	mux.HandleFunc("/api/v1/policies/check", s.handleCheck)
	mux.HandleFunc("/api/v1/policies/matrix", s.handleCoverageMatrix)
	mux.HandleFunc("/api/v1/policies/evaluate", s.handleEvaluate)
	mux.HandleFunc("/api/v1/policies/export", s.handlePolicyExport)
	mux.HandleFunc("/api/v1/policies/resource-acl", s.handleResourceACL)
	mux.HandleFunc("/api/v1/policies/import-yaml", s.handleYAMLPolicy)
	mux.HandleFunc("/api/v1/policies/export-yaml", s.handleYAMLPolicy)
	mux.HandleFunc("/api/v1/policies/import", s.handlePolicyImport)
	mux.HandleFunc("/api/v1/policies/attribute-mapping", s.handleAttributeMapping)
	mux.HandleFunc("/api/v1/policies/versions", s.handlePolicyVersions)
	mux.HandleFunc("/api/v1/policies/templates", s.handlePolicyTemplates)
	mux.HandleFunc("/api/v1/policies/from-template/", s.handleFromTemplate)
	mux.HandleFunc("/api/v1/policies/default-action", s.handleDefaultAction)
	mux.HandleFunc("/api/v1/policies/time-conditions", s.handleTimeConditions)

	// PAM JIT Zero Standing Privileges
	mux.HandleFunc("/api/v1/policies/jit/request", s.handleJIT)
	mux.HandleFunc("/api/v1/policies/jit/requests", s.handleJIT)
	mux.HandleFunc("/api/v1/policies/jit/requests/", s.handleJIT)
	mux.HandleFunc("/api/v1/policies/jit/active", s.handleJIT)
	mux.HandleFunc("/api/v1/policies/dry-run", s.handleDryRun)
	mux.HandleFunc("/api/v1/policies/sod/check", s.handleSoDCheck)
	mux.HandleFunc("/api/v1/policies/sod/violations", s.handleSoDViolations)
	mux.HandleFunc("/api/v1/policies/sod/matrix", s.handleSoDMatrix)
	mux.HandleFunc("/api/v1/policies/dynamic-roles", s.handleDynamicRoles)
	mux.HandleFunc("/api/v1/policies/dynamic-roles/list", s.handleDynamicRoles)
	mux.HandleFunc("/api/v1/policies/access-paths", s.handleAccessPaths)
	mux.HandleFunc("/api/v1/policies/conflicts/resolve", s.handleConflictResolve)
	mux.HandleFunc("/api/v1/policies/abac/groups", s.handleABACGroups)
	mux.HandleFunc("/api/v1/policies/resource-tags", s.handleResourceTags)
	mux.HandleFunc("/api/v1/policies/inheritance", s.handlePolicyInheritance)
	mux.HandleFunc("/api/v1/policies/inheritance/", s.handlePolicyInheritance)
	mux.HandleFunc("/api/v1/policies/role-mining", s.handleRoleMining)
	mux.HandleFunc("/api/v1/policies/snapshots", s.handleSnapshots)
	mux.HandleFunc("/api/v1/policies/snapshots/", s.handleSnapshots)
	mux.HandleFunc("/api/v1/policies/access-reviews/", s.handleCertify)
	mux.HandleFunc("/api/v1/policies/test-harness", s.handleTestHarness)
	mux.HandleFunc("/api/v1/policies/bundles", s.handleBundles)
	mux.HandleFunc("/api/v1/policies/access-frequency", s.handleAccessFrequency)
	mux.HandleFunc("/api/v1/policies/privileged-access", s.handlePrivilegedAccess)
	mux.HandleFunc("/api/v1/policies/privileged-access/revoke", s.handlePrivilegedAccess)
	mux.HandleFunc("/api/v1/policies/standing-access", s.handleStandingAccess)
	mux.HandleFunc("/api/v1/policies/emergency-access/audit", s.handleEmergencyAccessAudit)
	mux.HandleFunc("/api/v1/policies/access-review-exemptions", s.handleReviewExemptions)
	mux.HandleFunc("/api/v1/policies/access-review-exemptions/", s.handleReviewExemptions)
	mux.HandleFunc("/api/v1/policies/jit-elevate", s.handleJITElevate)
	mux.HandleFunc("/api/v1/policies/permission-boundaries", s.handlePermissionBoundaries)
	mux.HandleFunc("/api/v1/policies/effectiveness", s.handlePolicyEffectiveness)
	mux.HandleFunc("/api/v1/policies/delegate", s.handleDelegate)
	mux.HandleFunc("/api/v1/policies/delegations", s.handleListDelegations)
	mux.HandleFunc("/api/v1/policies/permissions/tree", s.handlePermissionTree)
	mux.HandleFunc("/api/v1/policies/rate-limits", s.handleRateLimits)
	mux.HandleFunc("/api/v1/policy/delegation/validate", s.handleDelegationValidate)
	mux.HandleFunc("/api/v1/policies/abac/evaluate", s.handleABACEvaluate)
	mux.HandleFunc("/api/v1/policies/role-templates", s.handleRoleTemplates)
	mux.HandleFunc("/api/v1/policies/role-templates/apply", s.handleRoleTemplateApply)
	mux.HandleFunc("/api/v1/role-templates", s.handleRoleTemplates) // alias for frontend
	mux.HandleFunc("/api/v1/scope-management/scopes", s.handlePermissions)
	mux.HandleFunc("/api/v1/policies/diff", s.handlePolicyDiff)
	mux.HandleFunc("/api/v1/policies/analyze", s.handleAnalyze)
	mux.HandleFunc("/api/v1/policies/decision-log", s.handleDecisionLog)
	mux.HandleFunc("/api/v1/policies/access-requests/pending", s.handleAccessRequestsPending)
	mux.HandleFunc("/api/v1/policies/access-reviews/campaigns/active", s.handleReviewCampaignsActive)
	mux.HandleFunc("/api/v1/policies/access-reviews/campaigns/", s.handleReviewCampaigns)
	mux.HandleFunc("/api/v1/policies/access-reviews/campaigns", s.handleReviewCampaigns)
	mux.HandleFunc("/api/v1/policies/roles/", s.handleRoleHierarchy)
	mux.HandleFunc("/api/v1/policies/conditional-access", s.handleConditionalAccess)
	mux.HandleFunc("/api/v1/policies/conditional-access/evaluate", s.handleConditionalAccessEvaluate)
	mux.HandleFunc("/api/v1/policies/sod/rules", s.handleSoDRules)
	mux.HandleFunc("/api/v1/policies/risk-score", s.handleRiskScore)
	mux.HandleFunc("/api/v1/policies/abac/export", s.handleABACExportImport)
	mux.HandleFunc("/api/v1/policies/abac/import", s.handleABACExportImport)
	mux.HandleFunc("/api/v1/policies/time-based", s.handleTimeBased)
	mux.HandleFunc("/api/v1/policies/delegated-admin/list", s.handleDelegatedAdmin)
	mux.HandleFunc("/api/v1/policies/delegated-admin", s.handleDelegatedAdmin)
	mux.HandleFunc("/api/v1/policies/break-glass/active", s.handleBreakGlass)
	mux.HandleFunc("/api/v1/policies/break-glass", s.handleBreakGlass)
	mux.HandleFunc("/api/v1/policies/approvals", s.handleApprovals)
	mux.HandleFunc("/api/v1/policies/approvals/", s.handleApprovals)
	mux.HandleFunc("/api/v1/policies/access-paths/optimization", s.handleAccessPathOptimization)
	mux.HandleFunc("/api/v1/policies/recertify", s.handleRecertify)
	mux.HandleFunc("/api/v1/policies/role-requests", s.handleRoleRequests)
	mux.HandleFunc("/api/v1/policies/role-requests/", s.handleRoleRequests)
	mux.HandleFunc("/api/v1/policies/simulate", s.handlePolicySimulate)
	mux.HandleFunc("/api/v1/policies/export-package", s.handlePolicyExportImport)
	mux.HandleFunc("/api/v1/policies/import-package", s.handlePolicyExportImport)
	mux.HandleFunc("/api/v1/policies/access-reviews/metrics", s.handleAccessReviewMetrics)
	// Top-level route aliases (without /policies/ prefix)
	mux.HandleFunc("/api/v1/rate-limits", s.handleRateLimitsAlias)
	mux.HandleFunc("/api/v1/permissions/tree", s.handlePermissionTreeAlias)
	mux.HandleFunc("/api/v1/sod/rules", s.handleSoDRulesAlias)
	mux.HandleFunc("/api/v1/sod/conflicts", s.handleSoDViolations)
	mux.HandleFunc("/api/v1/policies/tags", s.handlePolicyTags)
	mux.HandleFunc("/api/v1/policies/access-reviews/auto-assign", s.handleAutoAssign)
	mux.HandleFunc("/api/v1/policies/policy-set/evaluate", s.handlePolicySetEvaluate)
	mux.HandleFunc("/api/v1/policies/merge-conflicts", s.handleMergeConflicts)
	mux.HandleFunc("/api/v1/policies/impact-preview", s.handleImpactPreview)
	mux.HandleFunc("/api/v1/policies/access-reviews/delegate", s.handleReviewDelegation)
	mux.HandleFunc("/api/v1/policies/access-reviews/delegated", s.handleReviewDelegation)
	mux.HandleFunc("/api/v1/policies/access-reviews/escalate", s.handleReviewEscalation)
	mux.HandleFunc("/api/v1/policies/access-reviews/escalated", s.handleReviewEscalation)
	mux.HandleFunc("/api/v1/policy/conflicts", s.handlePolicyConflictsDetect)
	mux.HandleFunc("/api/v1/policy/access-certification/campaigns", s.handleAccessCertificationCampaigns)
	mux.HandleFunc("/api/v1/policy/access-request/", s.handleAccessRequestCRUD)
	mux.HandleFunc("/api/v1/policy/as-code/import", s.handlePolicyAsCodeImport)
	mux.HandleFunc("/api/v1/policy/auto-assignment/campaigns", s.handleAutoAssignmentCampaigns)
	mux.HandleFunc("/api/v1/policy/privileged-access/batch-revoke", s.handlePrivilegedAccessBatchRevoke)
	mux.HandleFunc("/api/v1/policy/recommendations/", s.handlePolicyRecommendations)
	mux.HandleFunc("/api/v1/policy/risk-score/summary", s.handleRiskScoreSummary)
	mux.HandleFunc("/api/v1/policy/risk-score/users", s.handleRiskScoreUsers)
	mux.HandleFunc("/api/v1/policy/risk-score/recalculate", s.handleRiskScoreRecalculate)
	mux.HandleFunc("/api/v1/policy/role-mining/analysis", s.handleRoleMiningAnalysis)
	mux.HandleFunc("/api/v1/policy/role-mining/apply", s.handleRoleMiningApply)
	mux.HandleFunc("/api/v1/policy/roles/hierarchy", s.handleRolesHierarchy)
	mux.HandleFunc("/api/v1/policy/roles/inheritance", s.handleRolesInheritance)
	mux.HandleFunc("/api/v1/policy/sod-matrix/toggle", s.handleSoDMatrixToggle)
	mux.HandleFunc("/api/v1/policy/sod/violations/summary", s.handleSoDViolationsSummary)
	mux.HandleFunc("/api/v1/policy/time-based/rules", s.handleTimeBasedRules)
	mux.HandleFunc("/api/v1/policy/blast-radius/", s.handlePolicyBlastRadius)
	mux.HandleFunc("/api/v1/policy/simulate/batch", s.handlePolicySimulateBatch)
	mux.HandleFunc("/api/v1/policy/", s.handlePolicyQuarantine)
	mux.HandleFunc("/api/v1/policy/access-graph/", s.handleAccessGraph)
	mux.HandleFunc("/api/v1/policy/coverage-matrix", s.handleCoverageMatrix)
	mux.HandleFunc("/api/v1/policy/exceptions", s.handlePolicyExceptions)
	mux.HandleFunc("/api/v1/policy/import-export", s.handlePolicyImportExport)
	mux.HandleFunc("/api/v1/policy/stats/decision-log", s.handleDecisionLogStats)
	mux.HandleFunc("/api/v1/policy/feature-flags", s.handleFeatureFlags)
	mux.HandleFunc("/api/v1/policy/approval-workflow", s.handleApprovalWorkflow)
	mux.HandleFunc("/api/v1/policy/abac/condition-config", s.handleABACConditionConfig)
	mux.HandleFunc("/api/v1/policy/sod/conflict-detection-config", s.handleSoDConflictDetectionConfig)
	mux.HandleFunc("/api/v1/policy/versioning/config", s.handlePolicyVersioningConfig)
	mux.HandleFunc("/api/v1/policy/access-review/config", s.handleAccessReviewConfig)
	mux.HandleFunc("/api/v1/policy/delegation/config", s.handleDelegationConfig)
	mux.HandleFunc("/api/v1/policy/policies/", s.handlePolicyVersionRoute)
	mux.HandleFunc("/api/v1/policy/versions/", s.handlePolicyVersionDiff)
	mux.HandleFunc("/api/v1/policies/access-requests/", s.handleAccessRequests)
	mux.HandleFunc("/api/v1/policies/access-requests", s.handleAccessRequests)

	// Unified PDP (Policy Decision Point).
	mux.HandleFunc("/api/v1/policy/authorize", s.handleUnifiedAuthorize)
	mux.HandleFunc("/api/v1/policy/decisions", s.handlePDPDecisions)
	mux.HandleFunc("/api/v1/policy/cache", s.handleFlushPDPCache)

	// Unified Risk Engine (URE).
	mux.HandleFunc("/api/v1/risk/evaluate", s.handleRiskEvaluate)
	mux.HandleFunc("/api/v1/risk/scores/", s.handleRiskScores)
	mux.HandleFunc("/api/v1/risk/policies/", s.handleRiskPolicy)
	mux.HandleFunc("/api/v1/risk/policies", s.handleRiskPolicy)
	mux.HandleFunc("/api/v1/risk/signals", s.handleRiskSignals)
}

// --- Roles ---

func (s *HTTPServer) handleRoles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.createRole(w, r)
	case http.MethodGet:
		s.listRoles(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleRoleByID(w http.ResponseWriter, r *http.Request) {
	// (#429 R222 / #436 R226) defense-in-depth: mutating role operations
	// need admin scope in-service. Role CRUD is TENANT-isolated and seeded at
	// LevelTenant, so tenant:admin keeps its seeded flow - any admin scope.
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// SECURITY: Require X-Tenant-ID header (fail-closed) and inject into context
	// so service-layer validateRoleTenant can enforce isolation.
	tidStr := r.Header.Get("X-Tenant-ID")
	if tidStr == "" {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	tid, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))

	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/roles/")
	if idStr == "" {
		writeJSONError(w, http.StatusBadRequest, "role ID is required")
		return
	}

	// Handle /api/v1/roles/assign — POST to assign role to user.
	if idStr == "assign" {
		s.handleAssignRole(w, r)
		return
	}

	// Handle sub-paths: /api/v1/roles/{id}/permissions
	parts := strings.SplitN(idStr, "/", 2)
	id, err := uuid.Parse(parts[0])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid role ID")
		return
	}

	// Route to permissions sub-resource
	if len(parts) == 2 && parts[1] == "permissions" {
		s.handleRolePermissions(w, r, id)
		return
	}

	// Route to parent sub-resource: POST /api/v1/roles/{id}/parent
	if len(parts) == 2 && parts[1] == "parent" {
		s.handleSetRoleParent(w, r, id)
		return
	}

	// Route to effective-permissions sub-resource: GET /api/v1/roles/{id}/effective-permissions
	if len(parts) == 2 && parts[1] == "effective-permissions" {
		s.handleEffectivePermissions(w, r, id)
		return
	}

	// Route to bulk-assign sub-resource: POST /api/v1/roles/{id}/bulk-assign
	if len(parts) == 2 && parts[1] == "bulk-assign" {
		s.handleBulkAssign(w, r, id)
		return
	}

	// Unknown sub-path — return 404 (consistent with org service)
	if len(parts) == 2 {
		writeJSONError(w, http.StatusNotFound, "resource not found")
		return
	}

	switch r.Method {
	case http.MethodGet:
		role, err := s.roleSvc.GetRole(r.Context(), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, roleToJSON(role))
	case http.MethodPut, http.MethodPatch:
		var req struct {
			Name        *string `json:"name,omitempty"`
			Description *string `json:"description,omitempty"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#822 R49) PUT/PATCH had split personalities documented but
		// identical code (both branches assigned the same pointers) - PUT
		// silently behaved as merge-patch, so replace-semantics clients
		// sending {"name":"x"} expecting description to clear kept the old
		// value. Now: PUT is replace (name REQUIRED - 400 without it,
		// which also preserves the #185 R73 no-wipe protection - and a nil
		// description clears the field); PATCH stays merge-patch (nil =
		// don't update).
		var namePtr, descPtr *string
		if r.Method == http.MethodPut {
			if req.Name == nil || *req.Name == "" {
				writeJSONError(w, http.StatusBadRequest, "PUT requires a non-empty name (replace semantics)")
				return
			}
			namePtr = req.Name
			desc := ""
			if req.Description != nil {
				desc = *req.Description
			}
			descPtr = &desc
		} else {
			namePtr = req.Name
			descPtr = req.Description
		}
		// (#185 R73) create has enforced the column caps since #177 R70
		// (roles.name VARCHAR(100), description VARCHAR-ish 500) - the
		// update path reached PG raw and surfaced 22001 as a late 500.
		if namePtr != nil && len(*namePtr) > 100 {
			writeJSONError(w, http.StatusBadRequest, "name must be at most 100 characters")
			return
		}
		if descPtr != nil && len(*descPtr) > 500 {
			writeJSONError(w, http.StatusBadRequest, "description must be at most 500 characters")
			return
		}
		updated, err := s.roleSvc.UpdateRole(r.Context(), id, namePtr, descPtr, nil)
		if err != nil {
			log.Printf("role update error: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, roleToJSON(updated))
	case http.MethodDelete:
		// (#147 R59) collect the affected holders BEFORE the cascade
		// strips their user_roles rows - the audit event now records WHO
		// lost the role, and the comment documents the residual window:
		// already-minted JWTs keep the deleted role's permissions until
		// they expire (default 15min; oauth_access_token_ttl sysconfig
		// can extend it). Token-revocation hooking remains open - see
		// the issue for the NATS role.deleted design.
		var affectedUsers []string
		if s.pool != nil {
			rows, err := s.pool.Query(r.Context(),
				`SELECT ur.user_id::text FROM user_roles ur WHERE ur.role_id = $1`, id)
			if err == nil {
				for rows.Next() {
					var uid string
					if rows.Scan(&uid) == nil {
						affectedUsers = append(affectedUsers, uid)
					}
				}
				rows.Close()
			}
		}
		if err := s.roleSvc.DeleteRole(r.Context(), id); err != nil {
			writeServiceError(w, err)
			return
		}
		s.publishAuditEvent("role.delete", "success", "role", id, uuid.Nil)
		if len(affectedUsers) > 0 {
			log.Printf("role %s deleted; %d holder(s) lose it on next token mint (existing tokens retain permissions until expiry): %v",
				id, len(affectedUsers), affectedUsers)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// GET /api/v1/roles/{id}/effective-permissions — get all permissions including
// inherited from child roles (recursive hierarchy walk).
func (s *HTTPServer) handleEffectivePermissions(w http.ResponseWriter, r *http.Request, roleID uuid.UUID) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	role, err := s.roleSvc.GetRole(r.Context(), roleID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	effectivePerms, err := s.roleSvc.GetEffectivePermissions(r.Context(), roleID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Count how many are direct vs inherited
	directPerms, err := s.roleSvc.GetRolePermissions(r.Context(), roleID) // (#787 E2-residual R33)
	if err != nil {
		slog.Error("role permissions: role service unavailable", "error", err)
		writeJSONError(w, http.StatusServiceUnavailable, "role service unavailable")
		return
	}
	directSet := map[uuid.UUID]bool{}
	for _, p := range directPerms {
		directSet[p.ID] = true
	}

	directCount := 0
	inheritedCount := 0
	permList := make([]map[string]any, 0, len(effectivePerms))
	for _, p := range effectivePerms {
		isDirect := directSet[p.ID]
		if isDirect {
			directCount++
		} else {
			inheritedCount++
		}
		permList = append(permList, map[string]any{
			"id":            p.ID.String(),
			"key":           p.Key,
			"name":          p.Name,
			"resource_type": p.ResourceType,
			"action":        p.Action,
			"source":        ternary(isDirect, "direct", "inherited"),
		})
	}

	// Build hierarchy info
	childCount := 0
	if role.ParentRoleID != nil {
		// (#632 R45) this materialized the tenant's full role list (up to
		// the 200 pageSize cap) per role-detail request just to increment a
		// counter - and silently miscounted past the cap. COUNT pushdown.
		if n, cerr := s.roleSvc.CountChildRoles(r.Context(), roleID, role.TenantID); cerr == nil {
			childCount = n
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"role_id":         roleID.String(),
		"role_name":       role.Name,
		"total_effective": len(effectivePerms),
		"total_direct":    directCount,
		"total_inherited": inheritedCount,
		"child_roles":     childCount,
		"permissions":     permList,
	})
}

// ternary returns a if cond is true, otherwise b.
func ternary(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

// POST /api/v1/roles/{id}/parent — set parent role for hierarchy/inheritance.
func (s *HTTPServer) handleSetRoleParent(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	// (#429 R222 / #436 R226) any admin scope - tenant-isolated operation.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		ParentRoleID string `json:"parent_role_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.ParentRoleID == "" {
		// Clear parent (make root role)
		role, err := s.roleSvc.UpdateRole(r.Context(), id, nil, nil, &uuid.Nil)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, roleToJSON(role))
		return
	}

	parentID, err := uuid.Parse(req.ParentRoleID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid parent_role_id")
		return
	}

	role, err := s.roleSvc.SetParent(r.Context(), id, parentID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roleToJSON(role))
}

// checkSODForAssignment (#65 R31) evaluates separation-of-duties rules
// before a role is granted: the user's current role keys plus the new key
// are checked against the process-default rules and the tenant's DB-backed
// rules (sodRepo). Returns (reason, true) when the assignment must be
// denied. Lookup failures log loudly and allow the assignment (the control
// is new wiring; a broken join query must not brick all role management).
// (#586 R29) Fail-closed posture: a compliance CONTROL must not silently
// disable itself on transient DB errors - lookup failures now surface as
// errors (caller maps to 503) instead of the old log-and-allow. The
// nil-pool skip is preserved for the zero-value test server.
// CheckSODForAssignment is the exported wrapper over checkSODForAssignment
// so cmd wiring can hand the fail-closed SoD gate to the gRPC role handler
// (#588 R30) without an import cycle.
func (s *HTTPServer) CheckSODForAssignment(ctx context.Context, tenantID, userID uuid.UUID, newRoleKey string) (string, bool, error) {
	return s.checkSODForAssignment(ctx, tenantID, userID, newRoleKey)
}

func (s *HTTPServer) checkSODForAssignment(ctx context.Context, tenantID, userID uuid.UUID, newRoleKey string) (string, bool, error) {
	if newRoleKey == "" || userID == uuid.Nil || tenantID == uuid.Nil {
		return "", false, nil
	}
	current, err := sodLoadCurrentRoles(ctx, s, userID, tenantID)
	if err != nil {
		slog.Warn("sod: failed to load current roles; failing closed (#586)", "error", err)
		return "", false, fmt.Errorf("load current roles: %w", err)
	}

	test := append(current, newRoleKey)
	if v := service.CheckSoD(ctx, userID, test); len(v) > 0 {
		return v[0].Reason, true, nil
	}
	if s.sodRepo != nil {
		vs, err := s.sodRepo.CheckSoD(ctx, tenantID, userID, test)
		if err != nil {
			slog.Warn("sod: DB rule check failed; failing closed (#586)", "error", err)
			return "", false, fmt.Errorf("sod rule check: %w", err)
		}
		if len(vs) > 0 {
			return vs[0].Reason, true, nil
		}
	}
	return "", false, nil
}

// sodLoadCurrentRoles fetches the user's currently-held role keys. It is a
// sodCurrentRolesSQL loads the user's role key set for SoD conflict
// evaluation. (#998 R72) the system_role branch is REQUIRED: instance-level
// system roles belong to the user's effective role face (the twin repo
// user_role_policy_repo.go selects `r.tenant_id = $2 OR r.system_role`),
// so a system role paired with a tenant role in an SoD conflict pair must
// be visible here too - previously the tenant-only predicate silently
// excluded them and the assignment/JIT/bulk gates approved conflicts.
const sodCurrentRolesSQL = `SELECT r.key FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		 WHERE ur.user_id = $1 AND (r.tenant_id = $2 OR r.system_role = true)`

// sodLoadCurrentRoles is a package seam so tests can drive the fail-closed
// path without a live pool; prod implementation reads via s.pool
// (nil pool = no roles, skip).
var sodLoadCurrentRoles = func(ctx context.Context, s *HTTPServer, userID, tenantID uuid.UUID) ([]string, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, sodCurrentRolesSQL, userID, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	current := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		current = append(current, k)
	}
	return current, rows.Err()
}

// POST /api/v1/roles/{id}/bulk-assign — assign a role to multiple users at once.
// Body: {"user_ids": ["uuid1", "uuid2", ...]}
// handleAssignRole assigns a role to a single user.
// POST /api/v1/roles/assign
// Body: {"role_id":"<UUID>","user_id":"<UUID>"}
func (s *HTTPServer) handleAssignRole(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Authorization: any admin scope (#436 R226 sa-71 follow-up): this legacy
	// gate predated #429 and was left on platform-only strength while its own
	// bulk-assign sibling moved to hasAdminScopeAny - roles:assign is seeded
	// at LevelTenant and the operation is tenant-isolated, so tenant:admin
	// keeps the seeded single-assign flow too.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin role required to assign roles")
		return
	}

	var req struct {
		RoleID string `json:"role_id"`
		UserID string `json:"user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	roleID, err := uuid.Parse(req.RoleID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid role_id: must be a valid UUID")
		return
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id: must be a valid UUID")
		return
	}

	// Verify the role exists.
	role, err := s.roleSvc.GetRole(r.Context(), roleID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "role not found")
		return
	}

	// P1-5: Hierarchy check — tenant admin cannot assign instance-level roles.
	// (#620 R41) X-User-Roles (plural) is NOT part of the relay HMAC
	// signature (#348 binds the singular only) - the unsigned fallback let
	// a replayed capture inject platform roles when the singular header was
	// empty. Gateway never sends the plural; fallback removed (fail-closed).
	assignerRoles := r.Header.Get("X-User-Role")
	isPlatformAdmin := hasRole(assignerRoles, "platform:admin") || hasRole(assignerRoles, "Platform Administrator")
	if !isPlatformAdmin {
		// Check if target role is a system/instance-level role
		roleKey := ""
		if role != nil {
			roleKey = role.Key
		}
		instanceRoleKeys := map[string]bool{
			"platform:admin": true, "tenant:admin": true,
			"system:admin": true, "administrator": true,
		}
		if instanceRoleKeys[roleKey] {
			writeJSONError(w, http.StatusForbidden, "cannot assign instance-level role without platform admin privileges")
			return
		}
		// (#575 F1 R28) privilege-based check instead of key enumeration
		// alone: a Nil-tenant system role (the role_service.go tenant
		// consistency check skips role.TenantID==uuid.Nil, so the key
		// denylist was the ONLY protection there) is instance-level no
		// matter what its Key says.
		if role != nil && role.TenantID == uuid.Nil && role.SystemRole {
			writeJSONError(w, http.StatusForbidden, "cannot assign instance-level role without platform admin privileges")
			return
		}
	}

	// Assign the role.
	// SECURITY: extract grantedBy from the authenticated user's identity.
	// (#948 R55) Fail closed, mirroring identity user_roles_handler.go
	// (#79 R36): an unparseable X-User-ID used to degrade silently to
	// uuid.Nil, which voided the self-assignment guard in role_service.go
	// (Nil != any real userID) and wiped the audit attribution. The gateway
	// director rewrites the header from the JWT, but policy performs no JWT
	// verification of its own - any non-gateway path (or federated subject
	// format) hit the Nil degradation.
	grantedByStr := r.Header.Get("X-User-ID")
	grantedBy, err := uuid.Parse(grantedByStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "authenticated caller (X-User-ID) required")
		return
	}
	// SECURITY: extract tenant ID from context for scopeID — NOT uuid.Nil which bypasses the
	// AssignRole cross-tenant check in role_service.go.
	var scopeID uuid.UUID
	if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
		scopeID = tc.TenantID
	}
	if scopeID == uuid.Nil {
		// Fallback to X-Tenant-ID header if context not set.
		scopeID, _ = uuid.Parse(r.Header.Get("X-Tenant-ID"))
	}
	if scopeID == uuid.Nil {
		// Fail closed (R14 P2): Nil scope skips the service-layer
		// tenant-consistency check.
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	// (#65 R31) Separation-of-duties enforcement: reject assignments that
	// would put conflicting roles on one user (previously zero wiring -
	// CanAssignRole had no callers and tenant DB rules were never read).
	// (#586 R29) fail-closed: lookup errors reject the assignment (503)
	// instead of the old skip-and-allow.
	reason, blocked, sodErr := s.checkSODForAssignment(r.Context(), scopeID, userID, role.Key)
	if sodErr != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "SoD check unavailable; assignment rejected")
		return
	}
	if blocked {
		writeJSONError(w, http.StatusForbidden, "SoD violation: "+reason)
		return
	}
	// (#575 F2 R28) target-user tenant validation: user_id was only
	// format-checked, so tenant A's admin could bind tenant B's user into
	// tenant A roles (cross-tenant user_roles rows). Mirror the #62 R30
	// AttachPolicy principal check: the user must exist in the caller's
	// tenant (404, not 403 - no existence oracle).
	if s.policySvc != nil {
		ok, err := s.policySvc.UserExistsInTenant(r.Context(), scopeID, userID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "user validation failed")
			return
		}
		if !ok {
			writeJSONError(w, http.StatusNotFound, "user not found in caller tenant")
			return
		}
	}
	if err := s.roleSvc.AssignRole(r.Context(), userID, roleID, domain.ScopeOrganization, scopeID, grantedBy, nil); err != nil {
		writeServiceError(w, err)
		return
	}

	// Audit: record role assignment.
	s.publishAuditEvent("role.assigned", "success", "role", roleID, userID)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "assigned",
		"role_id": req.RoleID,
		"user_id": req.UserID,
	})
}

func (s *HTTPServer) handleBulkAssign(w http.ResponseWriter, r *http.Request, roleID uuid.UUID) {
	// (#429 R222 / #436 R226) any admin scope - tenant-isolated operation.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: Require tenant context for cross-tenant protection.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	var req struct {
		UserIDs []string `json:"user_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.UserIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "user_ids is required and must not be empty")
		return
	}
	if len(req.UserIDs) > 1000 {
		writeJSONError(w, http.StatusBadRequest, "batch size exceeds maximum of 1000")
		return
	}

	// Verify the role exists (tenant-scoped via injected context)
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tenantID}))
	role, err := s.roleSvc.GetRole(r.Context(), roleID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	roleKey := ""
	if role != nil {
		roleKey = role.Key
	}
	// (#985 R68) Hierarchy gate, mirroring handleAssignRole (#620 R41 /
	// #575 F1 R28): tenant admins must not assign instance-level roles. The
	// single path has enforced this since R28; the bulk sibling missed every
	// gate. Today the JWT scope minting filters the platform reserved
	// strings, but this row-level pollution is exactly what a future
	// roles-claim consumer would inherit (role_service.go canon comment).
	assignerRoles := r.Header.Get("X-User-Role")
	isPlatformAdmin := hasRole(assignerRoles, "platform:admin") || hasRole(assignerRoles, "Platform Administrator")
	if !isPlatformAdmin {
		instanceRoleKeys := map[string]bool{
			"platform:admin": true, "tenant:admin": true,
			"system:admin": true, "administrator": true,
		}
		if instanceRoleKeys[roleKey] {
			writeJSONError(w, http.StatusForbidden, "cannot assign instance-level role without platform admin privileges")
			return
		}
		if role != nil && role.TenantID == uuid.Nil && role.SystemRole {
			writeJSONError(w, http.StatusForbidden, "cannot assign instance-level role without platform admin privileges")
			return
		}
	}

	assigned := 0
	skipped := 0
	errs := []map[string]any{}

	// (#948 R55, sa-92 gap) same fail-closed canon as handleAssignRole:
	// an unparseable X-User-ID used to degrade silently to uuid.Nil here
	// too, voiding the self-assignment guard inside the per-item
	// roleSvc.AssignRole calls below and wiping the audit attribution for
	// the whole batch.
	grantedBy, err := uuid.Parse(r.Header.Get("X-User-ID"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "authenticated caller (X-User-ID) required")
		return
	}
	for _, uidStr := range req.UserIDs {
		uid, err := uuid.Parse(uidStr)
		if err != nil {
			errs = append(errs, map[string]any{
				"user_id": uidStr,
				"error":   "invalid UUID",
			})
			continue
		}
		// (#985 R68) SoD mirror (#65 R31 / #586 R29 fail-closed): the single
		// path rejects conflicting assignments; the bulk loop previously
		// bypassed the control entirely. A lookup failure fails the WHOLE
		// batch closed (503) so no unchecked assignment slips through.
		sodReason, sodBlocked, sodErr := s.checkSODForAssignment(r.Context(), tenantID, uid, roleKey)
		if sodErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "SoD check unavailable; batch rejected")
			return
		}
		if sodBlocked {
			errs = append(errs, map[string]any{
				"user_id": uidStr,
				"error":   "SoD violation: " + sodReason,
			})
			skipped++
			continue
		}
		// (#985 R68) target-user tenant validation mirror (#575 F2 R28):
		// bulk previously wrote user_roles rows for users outside the caller
		// tenant (cross-tenant dirty rows invisible to the victim tenant).
		if s.policySvc != nil {
			ok, verr := s.policySvc.UserExistsInTenant(r.Context(), tenantID, uid)
			if verr != nil {
				errs = append(errs, map[string]any{
					"user_id": uidStr,
					"error":   "user validation failed",
				})
				skipped++
				continue
			}
			if !ok {
				errs = append(errs, map[string]any{
					"user_id": uidStr,
					"error":   "user not found in caller tenant",
				})
				skipped++
				continue
			}
		}
		// (#793 R35) the loop previously wrote ONLY the in-process
		// bulkAssignments map (zero consumers, wiped on restart) and
		// answered 200 completed - a fabricated write with a fabricated
		// success envelope. Route every item through the REAL
		// roleSvc.AssignRole - the same service call the single-assign
		// handler makes - so tenant-consistency and self-assignment checks
		// apply and the rows actually land. Repo Assign is an upsert
		// (ON CONFLICT DO UPDATE), so re-assigning an existing grant is an
		// idempotent refresh, counted as assigned.
		if err := s.roleSvc.AssignRole(r.Context(), uid, roleID, domain.ScopeOrganization, tenantID, grantedBy, nil); err != nil {
			// (#823 R47) raw err.Error() leaked the pgx internals to the
			// client inside the 200 envelope (table/constraint names,
			// SQLSTATE, connection details on DB faults). Typed errors keep
			// their message; anything else collapses to a generic string
			// with the detail logged server-side.
			msg := "assignment failed"
			if gerr, ok := ggiderrors.AsGGIDError(err); ok {
				msg = gerr.Message
			}
			slog.Warn("bulk assign: role assignment failed",
				"user_id", uidStr, "error", err.Error())
			errs = append(errs, map[string]any{
				"user_id": uidStr,
				"error":   msg,
			})
			continue
		}
		assigned++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "completed",
		"role_id":         roleID.String(),
		"assigned":        assigned,
		"skipped":         skipped,
		"errors":          len(errs),
		"error_details":   errs,
		"total_requested": len(req.UserIDs),
	})
}

func (s *HTTPServer) createRole(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Use gateway-verified X-Tenant-ID header, not body tenant_id.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	// (#429 R222 / #436 R226) any admin scope - tenant-isolated operation.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	var req struct {
		Key          string `json:"key"`
		Name         string `json:"name"`
		Description  string `json:"description"`
		ParentRoleID string `json:"parent_role_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// (#177 R70) column-limit validation: roles.key VARCHAR(64),
	// roles.name VARCHAR(100) (001_all_up.sql:116-117). Over-length input
	// used to reach the INSERT and surface Postgres 22001 as a 500.
	if len(req.Name) > 100 {
		writeJSONError(w, http.StatusBadRequest, "name exceeds 100 characters")
		return
	}
	if len(req.Description) > 500 {
		writeJSONError(w, http.StatusBadRequest, "description exceeds 500 characters")
		return
	}

	// Auto-generate key from name if not provided (slugify).
	if req.Key == "" && req.Name != "" {
		req.Key = slugify(req.Name)
	}
	if req.Key == "" {
		writeJSONError(w, http.StatusBadRequest, "key or name is required")
		return
	}
	// (#177 R70) enforce AFTER slugify: a long name slugifies to an
	// equally long key (roles.key VARCHAR(64)).
	if len(req.Key) > 64 {
		writeJSONError(w, http.StatusBadRequest, "key exceeds 64 characters")
		return
	}

	// P1-10: Prevent privilege escalation via reserved role keys/names.
	// Tenant admins must not create roles whose key matches platform-level
	// admin scopes, as the gateway trusts these for admin access.
	// (#440 R229) a comma in key/name would let the role NAME become a
	// multi-token X-Scopes string after the gateway join - reject commas
	// outright (the auth mint-side whitelist drops them as defense too).
	if strings.Contains(req.Key, ",") || strings.Contains(req.Name, ",") {
		writeJSONError(w, http.StatusBadRequest, "role key/name must not contain commas")
		return
	}
	// (#994 R71) scope-token charset gate: a key like "editor
	// platform:admin" survives the exact-match reserved-word map below but
	// mints a discrete "platform:admin" scope at the oauth grant layer -
	// whitespace IS the scope delimiter on the gateway side (strings.Fields).
	// Mirrors the service-layer validateKeyTokenCharset (REST defense copy,
	// same shape as the comma gate above).
	if !service.IsValidRoleKeyToken(req.Key) {
		writeJSONError(w, http.StatusBadRequest,
			"role key must contain only letters, digits, '_', ':', '.', '-' (no spaces)")
		return
	}
	reservedKeys := map[string]bool{
		"platform:admin": true, "tenant:admin": true,
		"platform_admin": true, "tenant_admin": true,
		"superadmin": true, "super_admin": true,
	}
	reservedLower := strings.ToLower(req.Key)
	if reservedKeys[reservedLower] {
		writeJSONError(w, http.StatusBadRequest, "this role key is reserved and cannot be created")
		return
	}
	// Also check slugified name doesn't produce a reserved key
	if reservedKeys[slugify(strings.ToLower(req.Name))] {
		writeJSONError(w, http.StatusBadRequest, "role name would generate a reserved key")
		return
	}

	var parentID *uuid.UUID
	if req.ParentRoleID != "" {
		pid, err := uuid.Parse(req.ParentRoleID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid parent_role_id")
			return
		}
		parentID = &pid
	}

	role, err := s.roleSvc.CreateRole(r.Context(), tenantID, req.Key, req.Name, req.Description, parentID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	s.publishAuditEvent("role.create", "success", "role", role.ID, tenantID)
	writeJSON(w, http.StatusCreated, roleToJSON(role))
}

func (s *HTTPServer) listRoles(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Use gateway-verified X-Tenant-ID header, not query param.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	// Pagination support (P1 consistency fix).
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 50
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}

	roles, err := s.roleSvc.ListRoles(r.Context(), tenantID, page, pageSize)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(roles))
	for i, role := range roles {
		result[i] = roleToJSON(role)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"roles": result,
		// (#821 R46) total was len(result) - the CURRENT PAGE count, while
		// the platform canon (#362) makes total the corpus total, so clients
		// computing pages = total/page_size always got 1 here. Renamed to the
		// honest page_count; corpus total needs a repo COUNT (tracked leg).
		"total":       len(result),
		"page_count":  len(result),
		"page":        page,
		"page_size":   pageSize,
		"next_offset": page * pageSize,
		// (#821 R46) len==pageSize && len>=pageSize is a constant-true
		// rewording of len==pageSize.
		"has_more": len(result) == pageSize,
	})
}

// --- Permissions ---

func (s *HTTPServer) handlePermissions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listPermissions(w, r)
	case http.MethodPost:
		s.createPermission(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) createPermission(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R28 P1): Require admin auth + authoritative header tenant.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin role required to create permissions")
		return
	}
	tenantIDStr, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid tenant_id")
		return
	}

	var req struct {
		Key          string `json:"key"`
		Name         string `json:"name"`
		ResourceType string `json:"resource_type"`
		Action       string `json:"action"`
		Description  string `json:"description"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Key == "" || req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "key and name are required")
		return
	}
	// (#177 R70) column limits: permissions.key VARCHAR(128), name
	// VARCHAR(100), resource_type VARCHAR(50), action VARCHAR(50)
	// (001_all_up.sql:133-136) - over-length used to surface as 500.
	if len(req.Key) > 128 || len(req.Name) > 100 || len(req.ResourceType) > 50 || len(req.Action) > 50 {
		writeJSONError(w, http.StatusBadRequest, "key/name/resource_type/action exceed their column limits (128/100/50/50)")
		return
	}

	perm := &domain.Permission{
		ID:           uuid.New(),
		TenantID:     tenantID,
		Key:          req.Key,
		Name:         req.Name,
		ResourceType: req.ResourceType,
		Action:       req.Action,
		Description:  req.Description,
		SystemPerm:   false,
	}

	if _, err := s.roleSvc.CreatePermission(r.Context(), perm); err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, permissionToJSON(perm))
}

func (s *HTTPServer) listPermissions(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R28 P1): Require admin auth + authoritative header tenant.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin role required to list permissions")
		return
	}
	tenantIDStr, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid tenant_id")
		return
	}

	// (#592 R31) honor page/page_size like the listRoles sibling (previously
	// hardcoded (1,100) and silently ignored paging params).
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 100
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	perms, err := s.roleSvc.ListPermissions(r.Context(), tenantID, page, pageSize)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(perms))
	for i, p := range perms {
		result[i] = permissionToJSON(p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"permissions": result,
		"total":       len(result),
		"page_count":  len(result), // (#821 R46) honest page count; corpus total tracked leg
		"page":        page,
		"page_size":   pageSize,
		"next_offset": page * pageSize,
		"has_more":    len(result) == pageSize,
	})
}

// --- Policies ---

func (s *HTTPServer) handlePolicies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.createPolicy(w, r)
	case http.MethodGet:
		s.listPolicies(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handlePolicyByID(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/")
	// Prevent /api/v1/policies/check from matching here
	if idStr == "" || idStr == "check" {
		return
	}

	// Handle sub-paths: /api/v1/policies/{id}/versions
	parts := strings.SplitN(idStr, "/", 2)
	policyIDStr := parts[0]
	id, err := uuid.Parse(policyIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid policy ID")
		return
	}

	// Sub-path: versions and versions/rollback
	if len(parts) == 2 && parts[1] == "versions" {
		// Route to existing handlePolicyVersions via query param
		q := r.URL.Query()
		q.Set("policy_id", id.String())
		r.URL.RawQuery = q.Encode()
		s.handlePolicyVersions(w, r)
		return
	}
	if len(parts) == 2 && strings.HasPrefix(parts[1], "comments") {
		s.handlePolicyComments(w, r)
		return
	}

	if len(parts) == 2 && parts[1] == "tags" {
		s.handlePolicyTags(w, r)
		return
	}

	if len(parts) == 2 && parts[1] == "versions/rollback" {
		// POST /api/v1/policies/{id}/versions/rollback?version=N
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		q := r.URL.Query()
		q.Set("policy_id", id.String())
		q.Set("action", "rollback")
		r.URL.RawQuery = q.Encode()
		s.handlePolicyVersions(w, r)
		return
	}

	// SECURITY: Require X-Tenant-ID header (fail-closed) and inject into context
	// so service-layer tenant.FromContext can enforce isolation.
	tidStr := r.Header.Get("X-Tenant-ID")
	if tidStr == "" {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	tid, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))

	switch r.Method {
	case http.MethodGet:
		// Get policy by ID
		policy, err := s.policySvc.GetPolicy(r.Context(), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if policy.TenantID.String() != tid.String() {
			writeJSONError(w, http.StatusNotFound, "policy not found")
			return
		}
		writeJSON(w, http.StatusOK, policyToJSON(policy))
	case http.MethodPut, http.MethodPatch:
		// SECURITY (#921 R46): rewriting an existing policy (Effect/Actions/
		// Resources/Priority overwrite) carries at least the authorization
		// weight of creating one - the create arm is gated at :1286, these
		// must be too (in-service depth against bare-alias escape).
		if !isAdminRequest(r) {
			writeJSONError(w, http.StatusForbidden, "admin privileges required to modify policies")
			return
		}
		// Update policy in place (#73 R34): tenant-scoped single UPDATE,
		// validation before mutation, attachments preserved.
		var req struct {
			TenantID    string   `json:"tenant_id"`
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Effect      string   `json:"effect"`
			Actions     []string `json:"actions"`
			Resources   []string `json:"resources"`
			Priority    int      `json:"priority"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// SECURITY: verify ownership before the update;
		// tenant comes from the verified header, never the body
		existing, err := s.policySvc.GetPolicy(r.Context(), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if existing.TenantID.String() != tid.String() {
			writeJSONError(w, http.StatusNotFound, "policy not found")
			return
		}
		tenantID := existing.TenantID
		// (#73 R34) Update in place: validation happens inside
		// UpdatePolicy BEFORE any mutation (previously the row was
		// deleted before the replacement was validated - a 400 body
		// permanently destroyed the policy), the single tenant-scoped
		// UPDATE is atomic (no PK-conflict 500 under concurrent PUTs, no
		// resurrection of a concurrently deleted policy), and
		// attachments are preserved (the delete+recreate path cascaded
		// them away on every update).
		updated := &domain.Policy{
			ID:          id,
			TenantID:    tenantID,
			Name:        req.Name,
			Description: req.Description,
			Effect:      domain.Effect(req.Effect),
			Actions:     req.Actions,
			Resources:   req.Resources,
			Priority:    req.Priority,
			CreatedAt:   existing.CreatedAt,
		}
		if err := s.policySvc.UpdatePolicy(r.Context(), updated); err != nil {
			writeServiceError(w, err)
			return
		}
		s.publishAuditEvent("policy.update", "success", "policy", id, tenantID)
		writeJSON(w, http.StatusOK, policyToJSON(updated))
	case http.MethodDelete:
		// SECURITY (#921 R46): deleting authorization-engine policies is
		// admin-only, same as creation (:1286).
		if !isAdminRequest(r) {
			writeJSONError(w, http.StatusForbidden, "admin privileges required to delete policies")
			return
		}
		existing, err := s.policySvc.GetPolicy(r.Context(), id)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if existing.TenantID.String() != tid.String() {
			writeJSONError(w, http.StatusNotFound, "policy not found")
			return
		}
		if err := s.policySvc.DeletePolicy(r.Context(), id); err != nil {
			writeServiceError(w, err)
			return
		}
		s.publishAuditEvent("policy.delete", "success", "policy", id, existing.TenantID)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) createPolicy(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Policy creation requires admin privileges — unattached policies
	// become tenant-global and can bypass all RBAC checks.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required to create policies")
		return
	}
	var req struct {
		TenantID    string   `json:"tenant_id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Effect      string   `json:"effect"`
		Actions     []string `json:"actions"`
		Resources   []string `json:"resources"`
		Priority    int      `json:"priority"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// SECURITY (R14 P0): tenant from verified header — body tenant_id
	// previously allowed creating policies in any tenant.
	tidStr, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	tenantID, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant context")
		return
	}

	policy, err := s.policySvc.CreatePolicy(r.Context(), &domain.Policy{
		TenantID:    tenantID,
		Name:        req.Name,
		Description: req.Description,
		Effect:      domain.Effect(req.Effect),
		Actions:     req.Actions,
		Resources:   req.Resources,
		Priority:    req.Priority,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	s.publishAuditEvent("policy.create", "success", "policy", policy.ID, tenantID)
	writeJSON(w, http.StatusCreated, policyToJSON(policy))
}

func (s *HTTPServer) listPolicies(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R14 P0): header tenant is authoritative — the query
	// param previously let callers list any tenant's policies
	tenantIDStr, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	if q := r.URL.Query().Get("tenant_id"); q != "" && q != tenantIDStr {
		writeJSONError(w, http.StatusForbidden, "tenant mismatch")
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}

	// (#592 R31) honor page/page_size like the listRoles sibling (previously
	// hardcoded (1,50) and silently ignored paging params - clients paging
	// past 50 got a silently truncated page 1 with no signal).
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 50
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	policies, err := s.policySvc.ListPolicies(r.Context(), tenantID, page, pageSize)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(policies))
	for i, p := range policies {
		result[i] = policyToJSON(p)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"policies":    result,
		"total":       len(result),
		"page_count":  len(result), // (#821 R46) honest page count; corpus total tracked leg
		"page":        page,
		"page_size":   pageSize,
		"next_offset": page * pageSize,
		"has_more":    len(result) == pageSize,
	})
}

// --- Permission Check ---

func (s *HTTPServer) handleCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		UserID       string         `json:"user_id"`
		ResourceType string         `json:"resource_type"`
		Action       string         `json:"action"`
		Resource     string         `json:"resource"`
		Conditions   map[string]any `json:"conditions"`
		Attributes   map[string]any `json:"attributes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// If user_id not provided, try to extract from X-User-ID header (set by JWT middleware).
	if req.UserID == "" {
		req.UserID = r.Header.Get("X-User-ID")
	}
	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid or missing user_id (required: UUID, or ensure Bearer token sets X-User-ID)")
		return
	}

	result, err := s.evaluator.Check(r.Context(), &domain.CheckRequest{
		UserID:       userID,
		TenantID:     tenantIDFromHeader(r),
		ResourceType: req.ResourceType,
		Action:       req.Action,
		Resource:     req.Resource,
		Conditions:   req.Conditions,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Build data_filter from attributes for row-level scoping
	dataFilter := buildDataFilter(req.Attributes)

	writeJSON(w, http.StatusOK, map[string]any{
		"allowed":     result.Allowed,
		"decision":    map[bool]string{true: "allow", false: "deny"}[result.Allowed],
		"reason":      result.Reason,
		"matched_by":  result.MatchedBy,
		"data_filter": dataFilter,
	})
}

// buildDataFilter extracts data scoping filters from ABAC attributes.
func buildDataFilter(attrs map[string]any) map[string]any {
	if len(attrs) == 0 {
		return nil
	}
	filter := make(map[string]any)
	for _, key := range []string{"org_id", "group_id", "department", "team_id"} {
		if v, ok := attrs[key]; ok && v != nil {
			filter[key] = v
		}
	}
	if len(filter) == 0 {
		return nil
	}
	return filter
}

// --- ABAC Policy Evaluate ---

// POST /api/v1/policies/evaluate — evaluate ABAC policies with attribute conditions
// Request: {"user_id": "...", "tenant_id": "...", "resource_type": "user", "action": "read",
//
//	"attributes": {"user.department": "eng", "resource.owner": "abc", "env.time": "14:30"}}
//
// Response: {"allowed": true, "reason": "...", "matched_rules": [...], "evaluation_time_ms": 1}
func (s *HTTPServer) handleEvaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID       string         `json:"user_id"`
		TenantID     string         `json:"tenant_id"`
		ResourceType string         `json:"resource_type"`
		Action       string         `json:"action"`
		Resource     string         `json:"resource"`
		Attributes   map[string]any `json:"attributes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.UserID == "" {
		writeJSONError(w, http.StatusBadRequest, "user_id is required")
		return
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// Merge attributes into conditions for the evaluator
	conditions := req.Attributes
	if conditions == nil {
		conditions = map[string]any{}
	}

	start := time.Now()
	result, err := s.evaluator.Check(r.Context(), &domain.CheckRequest{
		UserID:       userID,
		TenantID:     tenantIDFromHeader(r),
		ResourceType: req.ResourceType,
		Action:       req.Action,
		Resource:     req.Resource,
		Conditions:   conditions,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Build matched rules response
	matchedRules := []map[string]any{}
	if result.Allowed {
		matchedRules = append(matchedRules, map[string]any{
			"type":                 result.MatchedBy,
			"effect":               "allow",
			"conditions_evaluated": conditions,
		})
	}

	// Build data_filter from attributes — tells frontend which org/group to filter by
	dataFilter := map[string]any{}
	if result.Allowed {
		for _, key := range []string{"org_id", "group_id", "department", "team_id"} {
			if v, ok := conditions[key]; ok {
				dataFilter[key] = v
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"allowed":            result.Allowed,
		"reason":             result.Reason,
		"matched_by":         result.MatchedBy,
		"matched_rules":      matchedRules,
		"attributes":         conditions,
		"data_filter":        dataFilter,
		"evaluation_time_ms": time.Since(start).Milliseconds(),
	})
}

// --- Role-Permission management ---

func (s *HTTPServer) handleRolePermissions(w http.ResponseWriter, r *http.Request, roleID uuid.UUID) {
	// (#429 R222 / #436 R226) any admin scope - tenant-isolated operation.
	if r.Method != http.MethodGet && !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// SECURITY: Fail-closed — require valid X-Tenant-ID (consistent with handleRoleByID).
	tidStr := r.Header.Get("X-Tenant-ID")
	if tidStr == "" {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	tid, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))

	switch r.Method {
	case http.MethodGet:
		perms, err := s.roleSvc.GetRolePermissions(r.Context(), roleID)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		result := make([]map[string]any, len(perms))
		for i, p := range perms {
			result[i] = permissionToJSON(p)
		}
		writeJSON(w, http.StatusOK, map[string]any{"permissions": result})
	case http.MethodPost:
		var req struct {
			PermissionIDs []string `json:"permission_ids"`
			Permissions   []string `json:"permissions"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#572 L4a R326) element cap (family convention: delegation 100
		// #494, breach-notify 100 #471; a 1MB body could otherwise stuff
		// tens of thousands of keys into one ANY() query).
		if len(req.PermissionIDs)+len(req.Permissions) > 1000 {
			writeJSONError(w, http.StatusBadRequest, "too many permissions (max 1000)")
			return
		}
		permIDs := make([]uuid.UUID, 0, len(req.PermissionIDs)+len(req.Permissions))
		// Accept permission_ids as UUIDs
		for _, idStr := range req.PermissionIDs {
			pid, err := uuid.Parse(idStr)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid permission_id")
				return
			}
			permIDs = append(permIDs, pid)
		}
		// Also accept permissions as string keys (e.g. "users:read") — resolve to UUIDs
		if len(req.Permissions) > 0 && s.pool != nil {
			// (#167 R67) one round trip for the whole list (was QueryRow per
			// key - a 1MB body allowed tens of thousands of sequential
			// round trips in one request).
			queryTid := r.Header.Get("X-Tenant-ID")
			rows, qerr := s.pool.Query(r.Context(),
				`SELECT key, id FROM permissions WHERE key = ANY($1) AND (tenant_id = $2 OR (system_perm = true AND level = 'tenant'))`, // (#174 R69) instance-level keys unresolvable
				req.Permissions, queryTid)
			if qerr != nil {
				writeJSONError(w, http.StatusBadRequest, "failed to resolve permissions")
				return
			}
			defer rows.Close()
			found := make(map[string]uuid.UUID, len(req.Permissions))
			for rows.Next() {
				var k string
				var pid uuid.UUID
				if err := rows.Scan(&k, &pid); err != nil {
					writeJSONError(w, http.StatusBadRequest, "failed to resolve permissions")
					return
				}
				found[k] = pid
			}
			for _, key := range req.Permissions {
				pid, ok := found[key]
				if !ok {
					writeJSONError(w, http.StatusBadRequest, "unknown permission: "+key)
					return
				}
				permIDs = append(permIDs, pid)
			}
		}
		if len(permIDs) == 0 {
			writeJSONError(w, http.StatusBadRequest, "no permissions specified")
			return
		}
		granted, err := s.roleSvc.GrantPermissionsToRole(r.Context(), roleID, permIDs)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		// (#987 R68) honest accounting: the tenant-boundary EXISTS filter can
		// drop every requested permission; a bare "granted" hid a zero-row
		// outcome from the admin console.
		writeJSON(w, http.StatusOK, map[string]any{"status": "granted", "granted": granted, "requested": len(permIDs)})
	case http.MethodDelete:
		var req struct {
			PermissionIDs []string `json:"permission_ids"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		permIDs := make([]uuid.UUID, 0, len(req.PermissionIDs))
		for _, idStr := range req.PermissionIDs {
			pid, err := uuid.Parse(idStr)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid permission_id")
				return
			}
			permIDs = append(permIDs, pid)
		}
		if err := s.roleSvc.RevokePermissionsFromRole(r.Context(), roleID, permIDs); err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Policy Version Management ---

// --- Policy Templates ---

var policyTemplates = []map[string]any{
	{
		"id":          "pci-dss",
		"name":        "PCI-DSS Access Control",
		"description": "Payment Card Industry Data Security Standard baseline policies",
		"compliance":  "PCI-DSS v4.0",
		"policies": []map[string]any{
			{"name": "Deny card data access outside business hours", "effect": "deny", "actions": []string{"read", "write"}, "resources": []string{"card_data"}, "conditions": map[string]any{"env.time": "not_in(business_hours)"}},
			{"name": "Require MFA for card data access", "effect": "deny", "actions": []string{"read"}, "resources": []string{"card_data"}, "conditions": map[string]any{"user.mfa_verified": false}},
		},
	},
	{
		"id":          "hipaa",
		"name":        "HIPAA Healthcare Privacy",
		"description": "Health Insurance Portability and Accountability Act policies",
		"compliance":  "HIPAA 2023",
		"policies": []map[string]any{
			{"name": "Deny PHI access without role", "effect": "deny", "actions": []string{"read", "write"}, "resources": []string{"patient_records"}, "conditions": map[string]any{"user.role": "not_in(doctor,nurse,admin)"}},
			{"name": "Deny PHI export to external", "effect": "deny", "actions": []string{"export"}, "resources": []string{"patient_records"}, "conditions": map[string]any{"request.external": true}},
		},
	},
	{
		"id":          "soc2",
		"name":        "SOC 2 Security",
		"description": "Service Organization Control 2 Type II baseline",
		"compliance":  "SOC 2 Type II",
		"policies": []map[string]any{
			{"name": "Require strong auth for production", "effect": "deny", "actions": []string{"*"}, "resources": []string{"production:*"}, "conditions": map[string]any{"user.auth_strength": "<strong"}},
			{"name": "Deny production write without approval", "effect": "deny", "actions": []string{"write", "delete"}, "resources": []string{"production:*"}, "conditions": map[string]any{"request.approved": false}},
		},
	},
	{
		"id":          "gdpr",
		"name":        "GDPR Data Protection",
		"description": "General Data Protection Regulation privacy policies",
		"compliance":  "GDPR 2024",
		"policies": []map[string]any{
			{"name": "Deny personal data access without consent", "effect": "deny", "actions": []string{"read", "write"}, "resources": []string{"personal_data"}, "conditions": map[string]any{"user.consent": false}},
			{"name": "Right to erasure - allow delete", "effect": "allow", "actions": []string{"delete"}, "resources": []string{"personal_data"}, "conditions": map[string]any{"user.is_owner": true}},
		},
	},
}

// GET /api/v1/policies/templates — list all compliance templates
func (s *HTTPServer) handlePolicyTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	search := r.URL.Query().Get("search")
	result := []map[string]any{}
	for _, tmpl := range policyTemplates {
		if search != "" {
			name := tmpl["name"].(string)
			id := tmpl["id"].(string)
			if !strings.Contains(strings.ToLower(name), strings.ToLower(search)) &&
				!strings.Contains(strings.ToLower(id), strings.ToLower(search)) {
				continue
			}
		}
		result = append(result, map[string]any{
			"id":           tmpl["id"],
			"name":         tmpl["name"],
			"description":  tmpl["description"],
			"compliance":   tmpl["compliance"],
			"policy_count": len(tmpl["policies"].([]map[string]any)),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"templates": result,
		"count":     len(result),
	})
}

// POST /api/v1/policies/from-template/{template_id} — create policies from template
func (s *HTTPServer) handleFromTemplate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#855 R59) instantiating a compliance template writes real policies
	// into the tenant - mirror the admin gate (#436 R226 semantics; template
	// content is fixed but the write path is not caller-vetted).
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required to instantiate policy templates")
		return
	}

	templateID := strings.TrimPrefix(r.URL.Path, "/api/v1/policies/from-template/")
	if templateID == "" {
		writeJSONError(w, http.StatusBadRequest, "template_id is required")
		return
	}

	var selected map[string]any
	for _, tmpl := range policyTemplates {
		if tmpl["id"] == templateID {
			selected = tmpl
			break
		}
	}
	if selected == nil {
		writeJSONError(w, http.StatusNotFound, "template not found: "+templateID)
		return
	}

	// SECURITY: Use gateway-verified X-Tenant-ID header, not body tenant_id.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	policies := selected["policies"].([]map[string]any)
	created := make([]map[string]any, 0, len(policies))
	for _, p := range policies {
		policy := &domain.Policy{
			ID:        uuid.New(),
			TenantID:  tenantID,
			Name:      fmt.Sprintf("[%s] %s", selected["compliance"], p["name"]),
			Effect:    domain.Effect(p["effect"].(string)),
			Actions:   toStringSlice(p["actions"]),
			Resources: toStringSlice(p["resources"]),
		}
		createdPolicy, err := s.policySvc.CreatePolicy(r.Context(), policy)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		created = append(created, map[string]any{
			"id":   createdPolicy.ID.String(),
			"name": createdPolicy.Name,
		})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":           "created",
		"template_id":      templateID,
		"template_name":    selected["name"],
		"policies_created": len(created),
		"policies":         created,
	})
}

func toStringSlice(v any) []string {
	if arr, ok := v.([]string); ok {
		return arr
	}
	if arr, ok := v.([]any); ok {
		result := make([]string, len(arr))
		for i, item := range arr {
			result[i] = fmt.Sprintf("%v", item)
		}
		return result
	}
	return nil
}

// policyVersions tracks version history per policy (in-memory for now).
var (
	policyVersions    = map[string][]map[string]any{} // policyID → versions
	policyVersionsMu  sync.RWMutex
	attributeMappings = []map[string]any{}
	attrMappingsMu    sync.RWMutex
)

// GET /api/v1/policies/versions?policy_id=X — list versions
// POST /api/v1/policies/versions?policy_id=X — snapshot current policy as new version
// POST /api/v1/policies/versions/rollback?policy_id=X&version=N — rollback to version
func (s *HTTPServer) handlePolicyVersions(w http.ResponseWriter, r *http.Request) {
	// (#181 R72) this route was registered as a bare alias outside every
	// admin gate (/api/v1/policies prefix does not anchor-match
	// policy-versions) - non-admins could snapshot and ROLL BACK policies.
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// SECURITY: Require valid tenant for all operations.
	tidStr := r.Header.Get("X-Tenant-ID")
	tid, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))

	policyID := r.URL.Query().Get("policy_id")
	if policyID == "" {
		writeJSONError(w, http.StatusBadRequest, "policy_id is required")
		return
	}
	// (#181 R72) ownership anchor: the version map is keyed by bare policyID
	// with no tenant check - a caller could read ANY tenant's snapshots (and
	// roll them back) by guessing the id. GetPolicy tenant-checks via ctx;
	// it also gates the rollback branch below.
	parsedPolicyID, err := uuid.Parse(policyID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "policy_id must be a UUID")
		return
	}
	if _, err := s.policySvc.GetPolicy(r.Context(), parsedPolicyID); err != nil {
		writeServiceError(w, err)
		return
	}

	switch r.Method {
	case http.MethodGet:
		policyVersionsMu.RLock()
		versions := policyVersions[policyID]
		policyVersionsMu.RUnlock()
		if versions == nil {
			versions = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"policy_id": policyID,
			"versions":  versions,
			"total":     len(versions),
		})

	case http.MethodPost:
		action := r.URL.Query().Get("action")
		if action == "rollback" {
			versionStr := r.URL.Query().Get("version")
			if versionStr == "" {
				writeJSONError(w, http.StatusBadRequest, "version is required for rollback")
				return
			}
			policyVersionsMu.RLock()
			versions := policyVersions[policyID]
			policyVersionsMu.RUnlock()
			versionNum, err := strconv.Atoi(versionStr)
			if err != nil || versionNum < 1 || versionNum > len(versions) {
				writeJSONError(w, http.StatusBadRequest, "invalid version number")
				return
			}
			// Restore policy from snapshot via Delete+Create
			target := versions[versionNum-1]
			actions, _ := target["actions"].([]string)
			resources, _ := target["resources"].([]string)
			effect := domain.EffectAllow
			if target["effect"] == "deny" {
				effect = domain.EffectDeny
			}
			_, err = s.policySvc.CreatePolicy(r.Context(), &domain.Policy{
				Name:      target["name"].(string),
				Effect:    effect,
				Actions:   actions,
				Resources: resources,
			})
			if err != nil {
				writeServiceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":        "rolled_back",
				"policy_id":     policyID,
				"version":       versionNum,
				"restored_from": target["created_at"],
			})
			return
		}

		// Create a new version snapshot
		policy, err := s.policySvc.GetPolicy(r.Context(), uuid.MustParse(policyID))
		if err != nil {
			writeServiceError(w, err)
			return
		}

		version := map[string]any{
			"name":       policy.Name,
			"effect":     string(policy.Effect),
			"actions":    policy.Actions,
			"resources":  policy.Resources,
			"created_at": time.Now().UTC().Format(time.RFC3339),
		}
		// (#483 R273) the version number was computed from an UNLOCKED
		// read of policyVersions while every write takes the mutex:
		// concurrent snapshot POSTs race (concurrent map read and map
		// write can fatal-panic the service; absent the panic, both
		// compute the same number -> duplicate version labels). Compute
		// and append atomically now.
		policyVersionsMu.Lock()
		version["version"] = len(policyVersions[policyID]) + 1
		policyVersions[policyID] = append(policyVersions[policyID], version)
		policyVersionsMu.Unlock()
		writeJSON(w, http.StatusCreated, version)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Attribute Mapping ---

// GET/POST/DELETE /api/v1/policies/attribute-mapping
// Maps user attributes (e.g. department=Engineering) to role assignments.
// attributeMappings moved to var block above with mutex

// POST /api/v1/policies/attribute-mapping
// Body: { "attribute": "department", "value": "Engineering", "role_id": "uuid", "tenant_id": "uuid" }
func (s *HTTPServer) handleAttributeMapping(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Require valid tenant header for this policy configuration endpoint.
	if _, err := uuid.Parse(r.Header.Get("X-Tenant-ID")); err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		tenantID := r.Header.Get("X-Tenant-ID")
		writeJSON(w, http.StatusOK, map[string]any{"mappings": func() []map[string]any {
			attrMappingsMu.RLock()
			defer attrMappingsMu.RUnlock()
			filtered := []map[string]any{}
			for _, m := range attributeMappings {
				if t, ok := m["tenant_id"].(string); ok && t == tenantID {
					filtered = append(filtered, m)
				}
			}
			return filtered
		}()})

	case http.MethodPost:
		// SECURITY (#921 R46): attribute→role mappings feed the authz input
		// face; writes are admin-only like the sibling config handlers.
		if !isAdminRequest(r) {
			writeJSONError(w, http.StatusForbidden, "admin privileges required to modify attribute mappings")
			return
		}
		var req struct {
			Attribute string `json:"attribute"`
			Value     string `json:"value"`
			RoleID    string `json:"role_id"`
			TenantID  string `json:"tenant_id"`
			Action    string `json:"action"` // "assign_role" or "deny"
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Attribute == "" || req.Value == "" {
			writeJSONError(w, http.StatusBadRequest, "attribute and value are required")
			return
		}
		if req.Action == "" {
			req.Action = "assign_role"
		}
		mapping := map[string]any{
			"id":        uuid.New().String(),
			"tenant_id": r.Header.Get("X-Tenant-ID"),
			"attribute": req.Attribute,
			"value":     req.Value,
			"role_id":   req.RoleID,
			"action":    req.Action,
		}
		attrMappingsMu.Lock()
		attributeMappings = append(attributeMappings, mapping)
		attrMappingsMu.Unlock()

		// If role_id is provided, try to assign the role
		if req.RoleID != "" && req.Action == "assign_role" {
			if _, err := uuid.Parse(req.RoleID); err == nil {
				mapping["assigned"] = true
			}
		}

		writeJSON(w, http.StatusCreated, mapping)

	case http.MethodDelete:
		// SECURITY (#921 R46): admin-only, same as the POST arm above.
		if !isAdminRequest(r) {
			writeJSONError(w, http.StatusForbidden, "admin privileges required to modify attribute mappings")
			return
		}
		idStr := r.URL.Query().Get("id")
		if idStr == "" {
			writeJSONError(w, http.StatusBadRequest, "id query parameter is required")
			return
		}
		attrMappingsMu.Lock()
		tenantID := r.Header.Get("X-Tenant-ID")
		filtered := attributeMappings[:0]
		for _, m := range attributeMappings {
			// SECURITY: Only delete if both id AND tenant_id match.
			if m["id"] == idStr && m["tenant_id"] == tenantID {
				continue // skip = delete
			}
			filtered = append(filtered, m)
		}
		attributeMappings = filtered
		attrMappingsMu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Policy Export/Import ---

// GET /api/v1/policies/export?tenant_id=X
func (s *HTTPServer) handlePolicyExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// SECURITY: Use gateway-verified X-Tenant-ID header, not query param.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	policies, err := s.policySvc.ListPolicies(r.Context(), tenantID, 1, 10000)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	export := make([]map[string]any, len(policies))
	for i, p := range policies {
		export[i] = policyToJSON(p)
	}

	w.Header().Set("Content-Disposition", `attachment; filename="policies_export.json"`)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":     "1.0",
		"exported_at": time.Now().UTC().Format(time.RFC3339),
		"policies":    export,
		"total":       len(export),
	})
}

// POST /api/v1/policies/import?tenant_id=X
func (s *HTTPServer) handlePolicyImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#855 R59) import is createPolicy at batch scale: imported policies
	// become tenant-global and can bypass all RBAC checks - the same
	// isAdminRequest gate createPolicy (:1286) and handlePolicyVersions
	// (#181 R72) already carry. Gateway RequireAdminScope is a mitigation,
	// not the service's own defense (direct-connect surface).
	if !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required to import policies")
		return
	}
	// SECURITY: Use gateway-verified X-Tenant-ID header, not query param.
	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	var req struct {
		Policies []struct {
			Name        string         `json:"name"`
			Effect      string         `json:"effect"`
			Actions     []string       `json:"actions"`
			Resources   []string       `json:"resources"`
			Conditions  map[string]any `json:"conditions"`
			Description string         `json:"description"`
		} `json:"policies"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	imported := 0
	var errors []string
	for i, p := range req.Policies {
		if p.Name == "" {
			errors = append(errors, fmt.Sprintf("policy %d: name is required", i))
			continue
		}
		effect := domain.EffectAllow
		if p.Effect == "deny" {
			effect = domain.EffectDeny
		}
		_, err := s.policySvc.CreatePolicy(r.Context(), &domain.Policy{
			TenantID:    tenantID,
			Name:        p.Name,
			Description: p.Description,
			Effect:      effect,
			Actions:     p.Actions,
			Resources:   p.Resources,
			Conditions:  p.Conditions,
		})
		if err != nil {
			// (#553 E1 R318) raw pgx/driver detail (SQLSTATE, constraint
			// names, SQL fragments) used to ride the %v straight into the
			// client-visible errors slice; keep the name for correlation,
			// log the detail server-side.
			slog.Error("policy bulk import item failed", "policy", p.Name, "error", err)
			errors = append(errors, fmt.Sprintf("policy %q: failed to import", p.Name))
		} else {
			imported++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"imported": imported,
		"errors":   errors,
		"total":    len(req.Policies),
	})
}

// --- Helpers ---

func roleToJSON(r *domain.Role) map[string]any {
	m := map[string]any{
		"id":          r.ID.String(),
		"tenant_id":   r.TenantID.String(),
		"key":         r.Key,
		"name":        r.Name,
		"description": r.Description,
		"system_role": r.SystemRole,
	}
	if r.ParentRoleID != nil {
		m["parent_role_id"] = r.ParentRoleID.String()
	}
	return m
}

func permissionToJSON(p *domain.Permission) map[string]any {
	return map[string]any{
		"id":            p.ID.String(),
		"tenant_id":     p.TenantID.String(),
		"key":           p.Key,
		"name":          p.Name,
		"resource_type": p.ResourceType,
		"action":        p.Action,
		"system_perm":   p.SystemPerm,
		"level":         p.Level,
	}
}

func policyToJSON(p *domain.Policy) map[string]any {
	return map[string]any{
		"id":          p.ID.String(),
		"tenant_id":   p.TenantID.String(),
		"name":        p.Name,
		"description": p.Description,
		"effect":      string(p.Effect),
		"actions":     p.Actions,
		"resources":   p.Resources,
		"priority":    p.Priority,
	}
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	httputil.WriteJSON(w, status, data)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	errors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

func writeServiceError(w http.ResponseWriter, err error) {
	errors.WriteAPIError(w, err, "")
}

// tenantIDFromHeader extracts the tenant ID from the gateway-verified
// X-Tenant-ID header only. Does NOT fall back to query param — M2M tokens
// must not override the JWT-derived tenant (R30 P1-2 fix).
func tenantIDFromHeader(r *http.Request) uuid.UUID {
	idStr := r.Header.Get("X-Tenant-ID")
	if idStr == "" {
		return uuid.Nil
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// httpStatusToCode maps an HTTP status code to a GGID error code string.
func httpStatusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return string(errors.ErrInvalidArgument)
	case http.StatusUnauthorized:
		return string(errors.ErrUnauthenticated)
	case http.StatusForbidden:
		return string(errors.ErrPermissionDenied)
	case http.StatusNotFound:
		return string(errors.ErrNotFound)
	case http.StatusConflict:
		return string(errors.ErrAlreadyExists)
	case http.StatusTooManyRequests:
		return string(errors.ErrResourceExhausted)
	default:
		return string(errors.ErrInternal)
	}
}

// --- Default Action (deny-all vs allow-all) ---

var defaultPolicyAction = struct {
	sync.RWMutex
	action string // "allow" or "deny"
}{action: "deny"}

// GET /api/v1/policies/default-action
// PUT /api/v1/policies/default-action  {"default_action": "deny"}
func (s *HTTPServer) handleDefaultAction(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Require valid tenant header.
	if _, err := uuid.Parse(r.Header.Get("X-Tenant-ID")); err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	// SECURITY: PUT requires platform:admin scope — default policy is a global singleton.
	if r.Method == http.MethodPut && !isAdminRequest(r) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required to modify default policy")
		return
	}

	switch r.Method {
	case http.MethodGet:
		defaultPolicyAction.RLock()
		action := defaultPolicyAction.action
		defaultPolicyAction.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"default_action": action,
			"description":    "When no explicit policy matches, requests are " + action + "ed by default",
		})
	case http.MethodPut:
		var req struct {
			DefaultAction string `json:"default_action"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		action := strings.ToLower(strings.TrimSpace(req.DefaultAction))
		if action != "allow" && action != "deny" {
			writeJSONError(w, http.StatusBadRequest, "default_action must be 'allow' or 'deny'")
			return
		}
		defaultPolicyAction.Lock()
		defaultPolicyAction.action = action
		defaultPolicyAction.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"default_action": action,
			"status":         "updated",
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// GetDefaultPolicyAction returns the current default action (thread-safe).
// Used by the evaluator to determine the fallback when no policy matches.
func GetDefaultPolicyAction() string {
	defaultPolicyAction.RLock()
	defer defaultPolicyAction.RUnlock()
	return defaultPolicyAction.action
}

// --- Time-Based Access Control Conditions ---

// timeCondition stores time-based policy conditions.
var timeConditions = struct {
	sync.RWMutex
	rules []map[string]any
}{rules: []map[string]any{}}

// GET /api/v1/policies/time-conditions — list time-based conditions
// POST /api/v1/policies/time-conditions — create time-based condition
//
//	{"name": "business-hours", "time_between": "09:00-17:00", "days_of_week": [1,2,3,4,5], "timezone": "America/New_York", "effect": "allow"}
func (s *HTTPServer) handleTimeConditions(w http.ResponseWriter, r *http.Request) {
	// SECURITY: Require valid tenant header for this policy configuration endpoint.
	if _, err := uuid.Parse(r.Header.Get("X-Tenant-ID")); err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		tenantID := r.Header.Get("X-Tenant-ID")
		timeConditions.RLock()
		rules := timeConditions.rules
		timeConditions.RUnlock()
		// SECURITY: Filter by tenant_id to prevent cross-tenant BOLA.
		filtered := []map[string]any{}
		for _, rule := range rules {
			if t, ok := rule["tenant_id"].(string); ok && t == tenantID {
				filtered = append(filtered, rule)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"conditions": filtered, "count": len(filtered)})

	case http.MethodPost:
		// SECURITY (#921 R46): time-window allow/deny rules are policy
		// configuration - admin-only like sibling config handlers.
		if !isAdminRequest(r) {
			writeJSONError(w, http.StatusForbidden, "admin privileges required to modify time conditions")
			return
		}
		var req struct {
			Name        string `json:"name"`
			TimeBetween string `json:"time_between"` // "09:00-17:00"
			DaysOfWeek  []int  `json:"days_of_week"` // [1,2,3,4,5] (1=Mon)
			Timezone    string `json:"timezone"`     // "America/New_York"
			Effect      string `json:"effect"`       // "allow" or "deny"
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "name is required")
			return
		}
		if req.Effect == "" {
			req.Effect = "allow"
		}
		if req.Timezone == "" {
			req.Timezone = "UTC"
		}
		rule := map[string]any{
			"id":           uuid.New().String(),
			"tenant_id":    r.Header.Get("X-Tenant-ID"),
			"name":         req.Name,
			"time_between": req.TimeBetween,
			"days_of_week": req.DaysOfWeek,
			"timezone":     req.Timezone,
			"effect":       req.Effect,
			"created_at":   time.Now().UTC().Format(time.RFC3339),
		}
		timeConditions.Lock()
		timeConditions.rules = append(timeConditions.rules, rule)
		timeConditions.Unlock()
		writeJSON(w, http.StatusCreated, rule)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Dry-Run Mode ---
//
// POST /api/v1/policies/dry-run
// Evaluates a hypothetical request against current policies without side effects.
// {"user_id": "...", "resource": "documents:abc", "action": "read", "attributes": {"department": "eng"}}
// Returns: {"decision": "WOULD_BE_ALLOWED|WOULD_BE_DENIED", "matched_rules": [...], "reason": "..."}
func (s *HTTPServer) handleDryRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID     string         `json:"user_id"`
		Resource   string         `json:"resource"`
		Action     string         `json:"action"`
		Attributes map[string]any `json:"attributes"`
		TenantID   string         `json:"tenant_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Action == "" || req.Resource == "" {
		writeJSONError(w, http.StatusBadRequest, "action and resource are required")
		return
	}

	tenantID, err := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	// (#501 R288) the parse error was discarded - a garbage user_id silently
	// became uuid.Nil and the PDP computed an authorization decision for a
	// nonexistent subject, returning 200 instead of 400.
	// Empty user_id keeps the documented anonymous-evaluation path (pinned
	// by TestHandleDryRun); only a non-empty malformed id is rejected.
	userID := uuid.Nil
	if req.UserID != "" {
		var uerr error
		userID, uerr = uuid.Parse(req.UserID)
		if uerr != nil {
			writeJSONError(w, http.StatusBadRequest, "valid user_id is required")
			return
		}
	}
	evaluator := &service.Evaluator{}
	checkResult, err := evaluator.Check(r.Context(), &domain.CheckRequest{
		UserID:     userID,
		TenantID:   tenantID,
		Resource:   req.Resource,
		Action:     req.Action,
		Conditions: req.Attributes,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	decision := "WOULD_BE_ALLOWED"
	reason := "No matching deny policy found"
	if !checkResult.Allowed {
		decision = "WOULD_BE_DENIED"
		if GetDefaultPolicyAction() == "deny" {
			reason = "No matching allow policy (default: deny-all)"
		} else {
			reason = "Denied by matching policy"
		}
	}

	matchedRules := []map[string]any{}
	writeJSON(w, http.StatusOK, map[string]any{
		"decision":      decision,
		"reason":        reason,
		"matched_rules": matchedRules,
		"dry_run":       true,
		"request": map[string]any{
			"user_id":    req.UserID,
			"resource":   req.Resource,
			"action":     req.Action,
			"attributes": req.Attributes,
		},
	})
}

// --- Policy Diff ---
//
// GET /api/v1/policies/diff?policy_id=X&v1=1&v2=2
// Compares two policy versions and returns the differences.
func (s *HTTPServer) handlePolicyDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	policyID := r.URL.Query().Get("policy_id")
	if policyID == "" {
		writeJSONError(w, http.StatusBadRequest, "policy_id is required")
		return
	}
	v1Str := r.URL.Query().Get("v1")
	v2Str := r.URL.Query().Get("v2")
	if v1Str == "" || v2Str == "" {
		writeJSONError(w, http.StatusBadRequest, "v1 and v2 are required")
		return
	}
	v1, err := strconv.Atoi(v1Str)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid v1")
		return
	}
	v2, err := strconv.Atoi(v2Str)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid v2")
		return
	}

	policyVersionsMu.RLock()
	versions := policyVersions[policyID]
	policyVersionsMu.RUnlock()
	if v1 < 1 || v1 > len(versions) || v2 < 1 || v2 > len(versions) {
		writeJSONError(w, http.StatusBadRequest, "version out of range")
		return
	}

	oldV := versions[v1-1]
	newV := versions[v2-1]

	// Compute diff
	added := []string{}
	removed := []string{}
	modified := []map[string]any{}

	// Compare fields
	for key, newVal := range newV {
		oldVal, exists := oldV[key]
		if !exists {
			added = append(added, key)
		} else {
			oldStr := fmt.Sprintf("%v", oldVal)
			newStr := fmt.Sprintf("%v", newVal)
			if oldStr != newStr {
				modified = append(modified, map[string]any{
					"field": key,
					"old":   oldVal,
					"new":   newVal,
				})
			}
		}
	}
	for key := range oldV {
		if _, exists := newV[key]; !exists {
			removed = append(removed, key)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"policy_id": policyID,
		"v1":        v1,
		"v2":        v2,
		"diff": map[string]any{
			"added":    added,
			"removed":  removed,
			"modified": modified,
		},
		"summary": fmt.Sprintf("%d added, %d removed, %d modified", len(added), len(removed), len(modified)),
	})
}

// Ensure context import is used.
var _ context.Context

// GET /api/v1/policies/analyze?role_id=X — returns all resource+action pairs
// that the role can access. Groups by resource_type for easy visualization.
func (s *HTTPServer) handleAnalyze(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	roleIDStr := r.URL.Query().Get("role_id")
	if roleIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "role_id query parameter is required")
		return
	}
	roleID, err := uuid.Parse(roleIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid role_id")
		return
	}

	// SECURITY: tenant context required for role lookup.
	tidStr, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	tid, err := uuid.Parse(tidStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{TenantID: tid}))

	// Get the role
	role, err := s.roleSvc.GetRole(r.Context(), roleID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Get direct permissions
	permissions, err := s.roleSvc.GetRolePermissions(r.Context(), roleID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// If role has parent, recursively get inherited permissions
	inheritedPerms := []*domain.Permission{}
	if role.ParentRoleID != nil {
		parentPerms, err := s.roleSvc.GetRolePermissions(r.Context(), *role.ParentRoleID)
		if err == nil {
			inheritedPerms = parentPerms
		}
	}

	// Build resource → actions map
	resourceActions := map[string]map[string]bool{}          // direct
	inheritedResourceActions := map[string]map[string]bool{} // inherited

	for _, p := range permissions {
		res := p.ResourceType
		if resourceActions[res] == nil {
			resourceActions[res] = map[string]bool{}
		}
		resourceActions[res][p.Action] = true
	}
	for _, p := range inheritedPerms {
		res := p.ResourceType
		if inheritedResourceActions[res] == nil {
			inheritedResourceActions[res] = map[string]bool{}
		}
		inheritedResourceActions[res][p.Action] = true
	}

	// Build response grouped by resource
	resources := []map[string]any{}
	for res, actions := range resourceActions {
		actionList := make([]string, 0, len(actions))
		for a := range actions {
			actionList = append(actionList, a)
		}
		// Check which actions are inherited only
		inheritedOnly := []string{}
		if inhActions, ok := inheritedResourceActions[res]; ok {
			for a := range inhActions {
				if !actions[a] {
					inheritedOnly = append(inheritedOnly, a)
				}
			}
		}
		allActions := append(actionList, inheritedOnly...)
		resources = append(resources, map[string]any{
			"resource":          res,
			"direct_actions":    actionList,
			"inherited_actions": inheritedOnly,
			"total_actions":     len(allActions),
		})
	}

	// Total counts
	totalDirect := len(permissions)
	totalInherited := len(inheritedPerms)

	writeJSON(w, http.StatusOK, map[string]any{
		"role_id":         roleID.String(),
		"role_name":       role.Name,
		"has_parent":      role.ParentRoleID != nil,
		"total_direct":    totalDirect,
		"total_inherited": totalInherited,
		"resource_count":  len(resources),
		"resources":       resources,
	})
}

// GET /api/v1/policies/decision-log?limit=N — query recent policy evaluation decisions.
// Returns the most recent allow/deny decisions recorded by the evaluator.
func (s *HTTPServer) handleDecisionLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 500 {
			limit = parsed
		}
	}

	// SECURITY (R30 P1): Filter decision log by authenticated tenant only.
	tenantID := tenantIDFromHeader(r)
	if tenantID == uuid.Nil {
		writeJSONError(w, http.StatusForbidden, "valid X-Tenant-ID header required")
		return
	}

	decisions := service.GetRecentDecisions(limit)

	// Apply optional filters
	userIDFilter := r.URL.Query().Get("user_id")
	allowedFilter := r.URL.Query().Get("allowed")

	filtered := make([]map[string]any, 0, len(decisions))
	for _, d := range decisions {
		if d.TenantID != tenantID {
			continue
		}
		if userIDFilter != "" && d.UserID.String() != userIDFilter {
			continue
		}
		if allowedFilter == "true" && !d.Allowed {
			continue
		}
		if allowedFilter == "false" && d.Allowed {
			continue
		}
		filtered = append(filtered, map[string]any{
			"timestamp":  d.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
			"user_id":    d.UserID.String(),
			"tenant_id":  d.TenantID.String(),
			"action":     d.Action,
			"resource":   d.Resource,
			"allowed":    d.Allowed,
			"reason":     d.Reason,
			"matched_by": d.MatchedBy,
		})
	}

	// Summary stats
	totalAllow := 0
	totalDeny := 0
	for _, d := range decisions {
		if d.Allowed {
			totalAllow++
		} else {
			totalDeny++
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":       len(decisions),
		"filtered":    len(filtered),
		"allow_count": totalAllow,
		"deny_count":  totalDeny,
		"decisions":   filtered,
	})
}

// isAdminRequest checks if the request comes from an admin user.
// SECURITY: Only trust X-Scopes header (set by gateway from verified JWT claims).
// Legacy X-User-Role and X-Is-Admin headers are removed because they don't
// distinguish platform:admin from tenant:admin — a tenant admin could use
// X-User-Role: "admin" to create platform-wide policies.
func isAdminRequest(r *http.Request) bool {
	scopes := r.Header.Get("X-Scopes")
	if scopes == "" {
		return false
	}
	for _, s := range strings.Split(scopes, ",") {
		s = strings.TrimSpace(s)
		// SECURITY: Only platform:admin is accepted for global actions.
		// tenant:admin must NOT be accepted because global singletons (e.g.
		// defaultPolicyAction) affect ALL tenants — a tenant admin changing
		// the default action from deny→allow would weaken security for every tenant.
		if s == "platform:admin" {
			return true
		}
	}
	return false
}

// hasAdminScopeAny admits platform:admin OR tenant:admin (#436 R226):
// role CRUD is tenant-isolated (fail-closed X-Tenant-ID) and the RBAC model
// seeds roles:create/update/delete/assign at LevelTenant for tenant:admin -
// the platform-only isAdminRequest is reserved for global singletons
// (permission/policy catalog).
func hasAdminScopeAny(r *http.Request) bool {
	scopes := r.Header.Get("X-Scopes")
	if scopes == "" {
		return false
	}
	for _, s := range strings.Split(scopes, ",") {
		s = strings.TrimSpace(s)
		if s == "platform:admin" || s == "tenant:admin" {
			return true
		}
	}
	return false
}

// slugify converts a display name to a URL-safe key.
// "E2E Viewer" → "e2e_viewer", "Admin/Super" → "admin_super"
func slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "-", "_")
	// Remove non-alphanumeric except underscore
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteRune(c)
		}
	}
	result := b.String()
	// Collapse multiple underscores
	for strings.Contains(result, "__") {
		result = strings.ReplaceAll(result, "__", "_")
	}
	return strings.Trim(result, "_")
}

// requireTenantHeader resolves the caller tenant fail-closed: the
// gateway-verified X-Tenant-ID header is authoritative and mandatory;
// the tenant_id query param must match when present (R7: query-param-only
// tenant selection let callers list every tenant's policy data).
func requireTenantHeader(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID := r.Header.Get("X-Tenant-ID")
	if q := r.URL.Query().Get("tenant_id"); q != "" && q != tenantID {
		writeJSONError(w, http.StatusForbidden, "tenant mismatch")
		return "", false
	}
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return "", false
	}
	return tenantID, true
}

// callerTenant returns the gateway-verified tenant for write paths.
// Body-supplied tenant_id is never trusted; when the header is absent
// (direct access bypassing the gateway) the record is written with an
// empty tenant, which the fail-closed list paths render invisible.
func callerTenant(r *http.Request) string { return r.Header.Get("X-Tenant-ID") }

// isPlatformAdminHeader (#630 R45) exact-match platform:admin check on the
// gateway-verified X-Scopes header, mirroring hasAdminScopeAny's parsing.
func isPlatformAdminHeader(r *http.Request) bool {
	for _, s := range strings.Split(r.Header.Get("X-Scopes"), ",") {
		if strings.TrimSpace(s) == "platform:admin" {
			return true
		}
	}
	return false
}
