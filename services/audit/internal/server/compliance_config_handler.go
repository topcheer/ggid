package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
)

type ComplianceConfig struct {
	ComplianceFrameworks      []string          `json:"compliance_frameworks"`
	DataClassificationRules   map[string]string `json:"data_classification_rules"`
	RetentionPerCategory      map[string]int    `json:"retention_per_category"`
	LegalHoldConfig           map[string]any    `json:"legal_hold_config"`
	AutomatedDeletionSchedule map[string]any    `json:"automated_deletion_schedule"`
	CrossBorderTransferLog    bool              `json:"cross_border_transfer_log"`
}

// (#153 R61) swap/read of this global was unsynchronized; all access
// now under this mutex. Memory-only (restart resets to defaults).
var complianceConfigMu sync.RWMutex
var globalComplianceConfig = &ComplianceConfig{
	ComplianceFrameworks: []string{"soc2", "gdpr", "hipaa", "iso27001", "pci"},
	DataClassificationRules: map[string]string{
		"pii":       "restricted",
		"phi":       "restricted",
		"financial": "confidential",
		"public":    "public",
	},
	RetentionPerCategory: map[string]int{
		"restricted":   2555,
		"confidential": 1825,
		"internal":     1095,
		"public":       365,
	},
	LegalHoldConfig: map[string]any{
		"enabled":          true,
		"bypass_retention": true,
		"require_approval": true,
		"approver_role":    "legal_admin",
	},
	AutomatedDeletionSchedule: map[string]any{
		"enabled":         true,
		"frequency":       "daily",
		"batch_size":      1000,
		"dry_run_default": true,
	},
	CrossBorderTransferLog: true,
}

// validateComplianceConfig bounds the GDPR/legal-hold posture fields
// (#153 R61): negative or absurd retention days, or unbounded arbitrary
// JSON in LegalHold/AutomatedDeletion, used to be accepted verbatim.
func validateComplianceConfig(cfg *ComplianceConfig) string {
	if len(cfg.ComplianceFrameworks) > 32 {
		return "too many compliance_frameworks"
	}
	for _, f := range cfg.ComplianceFrameworks {
		if len(f) > 64 {
			return "framework name too long"
		}
	}
	if len(cfg.DataClassificationRules) > 100 || len(cfg.RetentionPerCategory) > 100 ||
		len(cfg.LegalHoldConfig) > 50 || len(cfg.AutomatedDeletionSchedule) > 50 {
		return "too many config entries"
	}
	for cat, days := range cfg.RetentionPerCategory {
		if len(cat) > 64 {
			return "retention category name too long"
		}
		// 1 day .. 100 years
		if days < 1 || days > 36500 {
			return "retention_per_category values must be 1..36500 days"
		}
	}
	for k, v := range cfg.DataClassificationRules {
		if len(k) > 64 {
			return "classification key too long"
		}
		if len(v) > 64 {
			return "classification value too long"
		}
	}
	return ""
}

func (s *HTTPServer) handleComplianceConfig(w http.ResponseWriter, r *http.Request) {
	// (#635 R46) the PUT mutation had no gate: any authenticated caller
	// could rewrite the config (echo-only today, but the same admin-scope
	// canon as sibling config handlers applies).
	if r.Method == http.MethodPut && !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		// (#167 R67) snapshot under the lock, encode AFTER release: the
		// encoder used to stream to the client socket while holding
		// complianceConfigMu.RLock - a stalled reader pinned the lock and
		// (writer preference) blocked every other GET and the PUT.
		complianceConfigMu.RLock()
		cfg := globalComplianceConfig
		complianceConfigMu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(cfg)
	case http.MethodPut:
		var cfg ComplianceConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if msg := validateComplianceConfig(&cfg); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		complianceConfigMu.Lock()
		globalComplianceConfig = &cfg
		complianceConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
