package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

type CorrelationRule struct {
	TenantID     string    `json:"tenant_id,omitempty"` // "" = seeded global rule
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	EventPattern string    `json:"event_pattern"`
	TimeWindow   string    `json:"time_window"` // e.g. "5m"
	Threshold    int       `json:"threshold"`
	AlertAction  string    `json:"alert_action"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
}

var (
	corrRuleMu sync.RWMutex
	corrRules  = []CorrelationRule{
		{ID: "cr-001", Name: "Brute Force Detection", EventPattern: "failed_login", TimeWindow: "5m", Threshold: 10, AlertAction: "block_ip", Enabled: true, CreatedAt: time.Now().UTC().Add(-48 * time.Hour)},
	}
)

// POST /api/v1/audit/correlation/rules — create correlation rule
// GET /api/v1/audit/correlation/rules — list rules
func (s *HTTPServer) handleCorrelationRules(w http.ResponseWriter, r *http.Request) {
	// (#107 R46) SECURITY: rules were a tenant-less global list - any
	// tenant:admin's rules (including alert_action values like block_ip)
	// were visible to every other tenant (the unfixed twin of #103
	// anomaly rules). Mirror the retention-policy pattern: mandatory
	// caller tenant (platform:admin bypass), stamped on write, filtered
	// on read. The seeded legacy rule (no tenant) stays platform-only.
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		// (#826 R48) tenant context alone authorized mutations - any
		// authenticated member could blind the detector / delete alert
		// rules / inject block_ip enforcement. Admin scope now required
		// (#815/#818 canon; the audit package never received it).
		if !isPlatform && !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			Name         string `json:"name"`
			EventPattern string `json:"event_pattern"`
			TimeWindow   string `json:"time_window"`
			Threshold    int    `json:"threshold"`
			AlertAction  string `json:"alert_action"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.EventPattern == "" || req.Threshold == 0 {
			writeJSONError(w, http.StatusBadRequest, "event_pattern and threshold required")
			return
		}
		// (#107 R46) threshold must be positive; time window a bounded
		// Go duration string.
		if req.Threshold < 0 {
			writeJSONError(w, http.StatusBadRequest, "threshold must be >= 0")
			return
		}
		if req.TimeWindow == "" {
			req.TimeWindow = "5m"
		}
		if _, err := time.ParseDuration(req.TimeWindow); err != nil {
			writeJSONError(w, http.StatusBadRequest, "time_window must be a duration like 5m")
			return
		}
		if callerTenant == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required to create rules")
			return
		}
		// (#626 R43) alert_action was persisted verbatim; enforcement
		// recognizes a closed set (mirror geofencing allow|deny|mfa canon).
		switch req.AlertAction {
		case "alert", "notify", "webhook", "email", "block_ip", "":
		default:
			writeJSONError(w, http.StatusBadRequest, "alert_action must be one of alert, notify, webhook, email, block_ip")
			return
		}
		rule := CorrelationRule{
			ID: "cr-" + uuid.New().String()[:8], TenantID: callerTenant, Name: req.Name, EventPattern: req.EventPattern,
			TimeWindow: req.TimeWindow, Threshold: req.Threshold, AlertAction: req.AlertAction,
			Enabled: true, CreatedAt: time.Now().UTC(),
		}
		corrRuleMu.Lock()
		corrRules = append(corrRules, rule)
		corrRuleMu.Unlock()
		writeJSON(w, http.StatusCreated, rule)
	case http.MethodGet:
		corrRuleMu.RLock()
		result := make([]CorrelationRule, 0, len(corrRules))
		for _, rl := range corrRules {
			if rl.TenantID == callerTenant || (isPlatform && callerTenant == "") {
				result = append(result, rl)
			}
		}
		corrRuleMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"rules": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
