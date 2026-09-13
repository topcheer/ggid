package httpserver

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
)

type AccessReviewConfig struct {
	ReviewCycle          string         `json:"review_cycle"`
	CustomCycleDays      int            `json:"custom_cycle_days"`
	ReviewerAssignment   string         `json:"reviewer_assignment"`
	NotificationSettings map[string]any `json:"notification_settings"`
	AutoRevokeOnFail     bool           `json:"auto_revoke_on_fail"`
	GracePeriodDays      int            `json:"grace_period_days"`
	ScopeFilters         []string       `json:"scope_filters"`
}

var defaultAccessReviewConfig = &AccessReviewConfig{
	ReviewCycle:        "quarterly",
	CustomCycleDays:    90,
	ReviewerAssignment: "manager",
	NotificationSettings: map[string]any{
		"advance_notice_days":    7,
		"reminder_interval_days": 3,
		"escalation_after_days":  14,
	},
	AutoRevokeOnFail: false,
	GracePeriodDays:  30,
	ScopeFilters:     []string{"active_only", "high_risk_roles", "privileged_access"},
}

// (#561 F5 R33) the old bare global `var globalAccessReviewConfig = &...` was
// read by GET and REPLACED by PUT with no synchronization - a data race the
// race detector flags and concurrent readers can observe torn maps through.
// atomic.Pointer gives lock-free reads and a clean swap.
var globalAccessReviewConfig atomic.Pointer[AccessReviewConfig]

func init() {
	cfg := *defaultAccessReviewConfig
	globalAccessReviewConfig.Store(&cfg)
}

// validateAccessReviewConfig enforces the field contract the old PUT lacked
// entirely (#561 F5): negative grace periods, absurd cycle days, unknown
// review cycles and free-text assignment strategies were persisted verbatim
// and echoed as 200.
func validateAccessReviewConfig(cfg *AccessReviewConfig) string {
	switch cfg.ReviewCycle {
	case "weekly", "monthly", "quarterly", "annual", "custom":
	default:
		return "review_cycle must be weekly|monthly|quarterly|annual|custom"
	}
	if cfg.ReviewCycle == "custom" {
		if cfg.CustomCycleDays < 1 || cfg.CustomCycleDays > 3650 {
			return "custom_cycle_days must be between 1 and 3650"
		}
	}
	switch cfg.ReviewerAssignment {
	case "manager", "peer", "security_team", "random":
	default:
		return "reviewer_assignment must be manager|peer|security_team|random"
	}
	if cfg.GracePeriodDays < 0 || cfg.GracePeriodDays > 365 {
		return "grace_period_days must be between 0 and 365"
	}
	if len(cfg.ScopeFilters) > 32 {
		return "scope_filters capped at 32 entries"
	}
	for _, f := range cfg.ScopeFilters {
		if len(f) > 128 {
			return "scope_filters entries capped at 128 chars"
		}
	}
	if len(cfg.NotificationSettings) > 32 {
		return "notification_settings capped at 32 keys"
	}
	return ""
}

func (s *HTTPServer) handleAccessReviewConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(globalAccessReviewConfig.Load())
	case http.MethodPut:
		var cfg AccessReviewConfig
		// (#561 F5 R33) single wrap - the second MaxBytesReader used to
		// wrap the first reader (dead double-wrap).
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if msg := validateAccessReviewConfig(&cfg); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		globalAccessReviewConfig.Store(&cfg)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// accessReviewConfigSnapshot is the read side for other policy handlers.
func accessReviewConfigSnapshot() AccessReviewConfig {
	return *globalAccessReviewConfig.Load()
}
