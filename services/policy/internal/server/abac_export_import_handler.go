package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ABACPolicySet represents an importable/exportable set of ABAC policies.
type ABACPolicySet struct {
	ID         string           `json:"id"`
	TenantID   string           `json:"tenant_id"`
	Name       string           `json:"name"`
	Version    string           `json:"version"`
	Policies   []ABACPolicyItem `json:"policies"`
	ExportedAt string           `json:"exported_at"`
}

type ABACPolicyItem struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Resource   string         `json:"resource"`
	Action     string         `json:"action"`
	Effect     string         `json:"effect"` // allow, deny
	Conditions map[string]any `json:"conditions"`
	Priority   int            `json:"priority"`
	Enabled    bool           `json:"enabled"`
}

var (
	abacPolicyMu sync.RWMutex
	abacPolicies = make(map[string]*ABACPolicySet)
)

// GET /api/v1/policies/abac/export — export all ABAC policies as JSON.
// POST /api/v1/policies/abac/import — import ABAC policy set from JSON.
func (s *HTTPServer) handleABACExportImport(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		tenantID, tok := requireTenantHeader(w, r)
		if !tok {
			return
		}
		abacPolicyMu.RLock()
		result := []*ABACPolicySet{}
		for _, ps := range abacPolicies {
			if tenantID != "" && ps.TenantID != tenantID {
				continue
			}
			result = append(result, ps)
		}
		abacPolicyMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"policy_sets": result,
			"count":       len(result),
			"format":      "json",
		})

	case http.MethodPost:
		// (#838 R52 F2) import neither read the tenant header nor bound
		// the set to it - a tenant-A user could POST a TenantID=tenant-B
		// set that tenant B's export then served back (cross-tenant
		// injection). Same admin gate as the #837/#815 family.
		tenantID, tok := requireTenantHeader(w, r)
		if !tok {
			return
		}
		if !hasAdminScopeAny(r) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var ps ABACPolicySet
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&ps); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#497 R285) array cap: the policies are retained forever in the
		// in-memory abacPolicies map with no eviction - a 1MB body packs
		// ~30k minimal items per import request. Capped like the #494
		// family; the un-evicted map itself is recorded as design debt.
		if len(ps.Policies) > 500 {
			writeJSONError(w, http.StatusBadRequest, "policies limited to 500 items per import")
			return
		}
		if ps.Name == "" {
			writeJSONError(w, http.StatusBadRequest, "name is required")
			return
		}
		// (#841 R54) content validation - the 1MB/500-item caps are shell
		// limits only; each item previously persisted unvalidated (any
		// Effect string, unbounded Conditions nesting, unbounded field
		// lengths). Mirrors the batch3a sibling pattern (:116-127 family).
		if len(ps.Name) > 256 {
			writeJSONError(w, http.StatusBadRequest, "name limited to 256 chars")
			return
		}
		for i, pol := range ps.Policies {
			if len(pol.Name) > 256 || len(pol.Resource) > 256 || len(pol.Action) > 256 {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("policy[%d]: name/resource/action limited to 256 chars", i))
				return
			}
			if pol.Effect != "allow" && pol.Effect != "deny" {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("policy[%d]: effect must be allow or deny", i))
				return
			}
			if depth(pol.Conditions) > 8 {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("policy[%d]: conditions nesting limited to 8 levels", i))
				return
			}
		}
		ps.ID = uuid.New().String()
		ps.TenantID = tenantID // (#838) bound to the CALLER's tenant, never the body
		if ps.Version == "" {
			ps.Version = "1.0"
		}
		ps.ExportedAt = time.Now().UTC().Format(time.RFC3339)
		abacPolicyMu.Lock()
		abacPolicies[ps.ID] = &ps
		abacPolicyMu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{
			"status":         "imported",
			"policy_set_id":  ps.ID,
			"policies_count": len(ps.Policies),
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// depth returns the maximum nesting depth of a decoded-JSON value
// (maps/slices recurse, scalars are depth 0). Guards Conditions against
// pathological nesting (#841 R54).
func depth(v any) int {
	switch t := v.(type) {
	case map[string]any:
		d := 0
		for _, c := range t {
			if cd := depth(c); cd > d {
				d = cd
			}
		}
		return d + 1
	case []any:
		d := 0
		for _, c := range t {
			if cd := depth(c); cd > d {
				d = cd
			}
		}
		return d + 1
	default:
		return 0
	}
}
