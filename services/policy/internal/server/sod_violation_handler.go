package httpserver

import (
	ggidtenant "github.com/ggid/ggid/pkg/tenant"

	"net/http"
	"sync"
	"time"

	"github.com/ggid/ggid/services/policy/internal/service"
)

// sodViolationRecord tracks a detected SoD violation with detection timestamp.
type sodViolationRecord struct {
	UserID           string    `json:"user_id"`
	ConflictingRoles []string  `json:"conflicting_roles"`
	RuleID           string    `json:"rule_id"`
	Reason           string    `json:"reason"`
	DetectedAt       time.Time `json:"detected_at"`
	// (#403 R208) the store is shared across tenants: without a tenant
	// dimension every reader leaks other tenants' role-conflict topology.
	TenantID string `json:"tenant_id,omitempty"`
}

// sodViolationStore holds detected violations keyed by a composite key.
var (
	sodViolationsMu     sync.RWMutex
	sodViolationsByUser = make(map[string][]*sodViolationRecord)
)

// RecordSoDViolation stores a violation for later reporting.
func RecordSoDViolation(tenantID, userID string, roles []string, ruleID, reason string) {
	sodViolationsMu.Lock()
	defer sodViolationsMu.Unlock()
	sodViolationsByUser[userID] = append(sodViolationsByUser[userID], &sodViolationRecord{
		UserID:           userID,
		ConflictingRoles: roles,
		RuleID:           ruleID,
		Reason:           reason,
		DetectedAt:       time.Now().UTC(),
		TenantID:         tenantID, // (#403 R208) populate so readers can scope
	})
}

// GET /api/v1/policies/sod/violations — list all active SoD violations.
// Query params: user_id (optional filter), tenant_id (optional filter).
func (s *HTTPServer) handleSoDViolations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userFilter := r.URL.Query().Get("user_id")

	// (#403 R208) fail-closed tenant scoping, mirroring the R158/#401
	// pattern: the doc comment promised an optional tenant filter that was
	// never implemented, and the gateway admin prefix is not a tenant
	// boundary (#400 precedent).
	tc, tcErr := ggidtenant.FromContext(r.Context())
	if tcErr != nil || tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantScope := tc.TenantID.String()

	// Collect violations from store
	sodViolationsMu.RLock()
	result := []*sodViolationRecord{}
	for uid, violations := range sodViolationsByUser {
		if userFilter != "" && uid != userFilter {
			continue
		}
		for _, v := range violations {
			if v.TenantID != tenantScope {
				continue // foreign-tenant or unscoped row: never emit
			}
			result = append(result, v)
		}
	}
	sodViolationsMu.RUnlock()

	// Also evaluate known rules against the SoD rule set to report potential conflicts
	// Check the service-layer rules and report them as "policy definitions"
	sodRules := service.GetSoDRules()

	writeJSON(w, http.StatusOK, map[string]any{
		"violations":      result,
		"violation_count": len(result),
		"active_rules":    sodRules,
		"rule_count":      len(sodRules),
	})
}
