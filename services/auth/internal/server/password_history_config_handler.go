package server

import (
	"net/http"
	"sync"
	"time"
)

// passwordHistoryConfig holds password history policy settings.
type passwordHistoryConfig struct {
	HistoryCount      int  `json:"history_count"`
	RotationRequired  bool `json:"rotation_required"`
	MinRotationDays   int  `json:"min_rotation_days"`
	EnforceComplexity bool `json:"enforce_complexity"`
}

var passwordHistoryCfgStore = struct {
	sync.RWMutex
	cfg passwordHistoryConfig
}{cfg: passwordHistoryConfig{
	HistoryCount: 5, RotationRequired: true, MinRotationDays: 90, EnforceComplexity: true,
}}

// GET/PUT /api/v1/auth/password-history/config
func (h *Handler) handlePasswordHistoryConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// (#458 R248 sa-138) the GET arm was gateless - it discloses the
		// platform's password-policy posture (complexity/rotation/history)
		// to any caller: reconnaissance aid for targeted credential
		// attacks. Same admin gate as the DLP list arm.
		if !hasAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}
		passwordHistoryCfgStore.RLock()
		cfg := passwordHistoryCfgStore.cfg
		passwordHistoryCfgStore.RUnlock()
		writeJSON(w, http.StatusOK, cfg)

	case http.MethodPut, http.MethodPost:
		// (#409 R210 + #458 R248) the store is a SINGLE global config -
		// one tenant:admin's PUT weakened complexity/rotation/history for
		// EVERY tenant, not just their own (the R210 comment said
		// "tenant-wide" but the store has no tenant dimension).
		// Platform-only until the config gains tenant attribution.
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			HistoryCount      int   `json:"history_count"`
			RotationRequired  *bool `json:"rotation_required"`
			MinRotationDays   int   `json:"min_rotation_days"`
			EnforceComplexity *bool `json:"enforce_complexity"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}

		passwordHistoryCfgStore.Lock()
		if req.HistoryCount > 0 {
			passwordHistoryCfgStore.cfg.HistoryCount = req.HistoryCount
		}
		if req.MinRotationDays > 0 {
			passwordHistoryCfgStore.cfg.MinRotationDays = req.MinRotationDays
		}
		if req.RotationRequired != nil {
			passwordHistoryCfgStore.cfg.RotationRequired = *req.RotationRequired
		}
		if req.EnforceComplexity != nil {
			passwordHistoryCfgStore.cfg.EnforceComplexity = *req.EnforceComplexity
		}
		cfg := passwordHistoryCfgStore.cfg
		passwordHistoryCfgStore.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"config":     cfg,
			"updated":    true,
			"updated_at": time.Now().UTC().Format(time.RFC3339),
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
