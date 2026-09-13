package httpserver

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
)

type PolicyVersioningConfig struct {
	MaxVersionsPerPolicy      int    `json:"max_versions_per_policy"`
	AutoArchiveAfterDays      int    `json:"auto_archive_after_days"`
	RollbackWindowDays        int    `json:"rollback_window_days"`
	ChangeTrackingLevel       string `json:"change_tracking_level"`
	ApprovalRequiredForRevert bool   `json:"approval_required_for_revert"`
	DiffFormat                string `json:"diff_format"`
}

var globalPolicyVersioningConfig = &PolicyVersioningConfig{
	MaxVersionsPerPolicy:      50,
	AutoArchiveAfterDays:      90,
	RollbackWindowDays:        30,
	ChangeTrackingLevel:       "diff",
	ApprovalRequiredForRevert: true,
	DiffFormat:                "unified",
}

// (#624 R43) unsynchronized pointer swap vs concurrent GET read - same
// family as #561/#607/#153; atomic.Pointer per repo canon.
var policyVersioningConfigP atomic.Pointer[PolicyVersioningConfig]

func init() { policyVersioningConfigP.Store(globalPolicyVersioningConfig) }

func (s *HTTPServer) handlePolicyVersioningConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(policyVersioningConfigP.Load()) // (#624 R43)
	case http.MethodPut:
		var cfg PolicyVersioningConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#628 R44) floor-only validation: AutoArchiveAfterDays and
		// RollbackWindowDays had NO checks (0 = archive immediately,
		// negative = already expired, 1e9 = never). Canon: #626 1..3650.
		if cfg.MaxVersionsPerPolicy < 1 || cfg.MaxVersionsPerPolicy > 1000 {
			writeJSONError(w, http.StatusBadRequest, "max_versions_per_policy must be between 1 and 1000")
			return
		}
		if cfg.AutoArchiveAfterDays < 1 || cfg.AutoArchiveAfterDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "auto_archive_after_days must be between 1 and 3650")
			return
		}
		if cfg.RollbackWindowDays < 1 || cfg.RollbackWindowDays > 3650 {
			writeJSONError(w, http.StatusBadRequest, "rollback_window_days must be between 1 and 3650")
			return
		}
		policyVersioningConfigP.Store(&cfg) // (#624 R43)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
