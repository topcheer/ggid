package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type ScopeLifecycle struct {
	ScopeID        string   `json:"scope_id"`
	RequestedScope string   `json:"requested_scope"`
	Requester      string   `json:"requester"`
	ApproverChain  []string `json:"approver_chain"`
	Status         string   `json:"status"`
	RiskLevel      string   `json:"risk_level"`
	AutoExpireDays int      `json:"auto_expire_days"`
	CreatedAt      string   `json:"created_at"`
}

type ScopeLifecycleRequest struct {
	RequestedScope string   `json:"requested_scope"`
	Requester      string   `json:"requester"`
	ApproverChain  []string `json:"approver_chain"`
	RiskLevel      string   `json:"risk_level"`
	AutoExpireDays int      `json:"auto_expire_days"`
}

var scopeLifecycleStore sync.Map

func handleScopeLifecycle(w http.ResponseWriter, r *http.Request) {
	// (#523 R304) admin gate, mirroring the sibling client_onboarding
	// handler's first-line canon - mutating POSTs previously required no
	// admin scope at all.
	if r.Method == http.MethodPost && !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req ScopeLifecycleRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.RequestedScope == "" {
			req.RequestedScope = "unknown:scope"
		}
		if req.Requester == "" {
			req.Requester = "system"
		}
		if len(req.ApproverChain) == 0 {
			req.ApproverChain = []string{"admin@ggid.dev"}
		}
		if req.RiskLevel == "" {
			req.RiskLevel = "medium"
		}
		// (#523 R304) validate the trust metadata a caller can now only set
		// as an admin: scope must be a sane two-segment shape (catalog
		// filtering would defeat the registry's purpose - it records NEW
		// scopes), risk level must be a known enum, approver entries sane.
		if len(req.RequestedScope) > 128 || !strings.Contains(req.RequestedScope, ":") {
			writeJSONError(w, r, http.StatusBadRequest, "requested_scope must be a two-segment scope (e.g. users:read)")
			return
		}
		switch req.RiskLevel {
		case "low", "medium", "high":
		default:
			writeJSONError(w, r, http.StatusBadRequest, "risk_level must be low, medium, or high")
			return
		}
		if len(req.ApproverChain) > 20 {
			writeJSONError(w, r, http.StatusBadRequest, "approver_chain exceeds maximum of 20 entries")
			return
		}
		for _, a := range req.ApproverChain {
			if a == "" || len(a) > 64 {
				writeJSONError(w, r, http.StatusBadRequest, "invalid approver entry in approver_chain")
				return
			}
		}
		if req.AutoExpireDays == 0 {
			req.AutoExpireDays = 90
		}
		// (#626 R43) negative and unbounded values were persisted verbatim;
		// sibling canon (retention policies) enforces 30..3650.
		if req.AutoExpireDays < 1 || req.AutoExpireDays > 3650 {
			writeJSONError(w, r, http.StatusBadRequest, "auto_expire_days must be between 1 and 3650")
			return
		}
		sl := ScopeLifecycle{
			ScopeID:        fmt.Sprintf("scope-lc-%d", time.Now().UnixNano()%100000),
			RequestedScope: req.RequestedScope,
			Requester:      req.Requester,
			ApproverChain:  req.ApproverChain,
			Status:         "pending",
			RiskLevel:      req.RiskLevel,
			AutoExpireDays: req.AutoExpireDays,
			CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		}
		scopeLifecycleStore.Store(sl.ScopeID, sl)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(sl)
	case http.MethodGet:
		var items []ScopeLifecycle
		scopeLifecycleStore.Range(func(_, v any) bool {
			items = append(items, v.(ScopeLifecycle))
			return true
		})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"scopes": items, "count": len(items)})
	default:
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
