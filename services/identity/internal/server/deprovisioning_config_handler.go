package server

import (
	"encoding/json"
	"net/http"
	"sync"
)

type DeprovisioningWorkflowStep string

const (
	DeprovisioningStepNotify          DeprovisioningWorkflowStep = "notify"
	DeprovisioningStepDisableSessions DeprovisioningWorkflowStep = "disable_sessions"
	DeprovisioningStepRevokeTokens    DeprovisioningWorkflowStep = "revoke_tokens"
	DeprovisioningStepArchiveData     DeprovisioningWorkflowStep = "archive_data"
	DeprovisioningStepNotifyManagers  DeprovisioningWorkflowStep = "notify_managers"
)

type DeprovisioningConfig struct {
	WorkflowSteps           []DeprovisioningWorkflowStep `json:"workflow_steps"`
	GracePeriodDays         int                          `json:"grace_period_days"`
	CascadeToLinkedAccounts bool                         `json:"cascade_to_linked_accounts"`
	DataRetentionPolicy     string                       `json:"data_retention_policy"`
	NotificationTemplates   map[string]string            `json:"notification_templates"`
	DryRun                  bool                         `json:"dry_run"`
}

// deprovisioningConfigMu guards the global pointer swap (#445 R234 sa-95
// residual - third mirror site of the same race family).
var (
	deprovisioningConfigMu     sync.RWMutex
	globalDeprovisioningConfig = &DeprovisioningConfig{
		WorkflowSteps: []DeprovisioningWorkflowStep{
			DeprovisioningStepNotify,
			DeprovisioningStepDisableSessions,
			DeprovisioningStepRevokeTokens,
			DeprovisioningStepArchiveData,
			DeprovisioningStepNotifyManagers,
		},
		GracePeriodDays:         7,
		CascadeToLinkedAccounts: false,
		DataRetentionPolicy:     "retain_90_days",
		NotificationTemplates: map[string]string{
			"user":    "deprovisioning_user_notification",
			"manager": "deprovisioning_manager_notification",
		},
		DryRun: false,
	}
)

// platformAdminScope reports whether the gateway-injected X-Scopes header
// carries platform:admin (cross-tenant operations, e.g. global config).
func platformAdminScope(scopes string) bool {
	// (#458 R254 sa-155) delegate to the canonical helper (bodies were
	// byte-identical; single source of truth now, callers untouched).
	return sbHasPlatformAdminScope(scopes)
}

func (h *HTTPHandler) handleDeprovisioningConfig(w http.ResponseWriter, r *http.Request) {
	// (#95 R42) SECURITY: global cross-tenant singleton - previously ANY
	// authenticated user could PUT (tamper state + data race) and GET
	// (leak retention policy / template names). Platform-admin only; a
	// per-tenant redesign (map[tenantID]*Config + RWMutex) is logged in
	// the issue for when this config gains a reader.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		deprovisioningConfigMu.RLock()
		cfg := globalDeprovisioningConfig
		deprovisioningConfigMu.RUnlock()
		json.NewEncoder(w).Encode(cfg)
	case http.MethodPut:
		var cfg DeprovisioningConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.GracePeriodDays < 0 {
			writeJSONError(w, http.StatusBadRequest, "grace_period_days must be non-negative")
			return
		}
		deprovisioningConfigMu.Lock()
		globalDeprovisioningConfig = &cfg
		deprovisioningConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
