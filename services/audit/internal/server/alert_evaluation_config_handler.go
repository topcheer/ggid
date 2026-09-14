package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
)

type AlertRule struct {
	Name      string `json:"name"`
	Condition string `json:"condition"`
	Severity  string `json:"severity"`
	Channel   string `json:"channel"`
}

type AlertEvaluationConfig struct {
	AlertRules         []AlertRule `json:"alert_rules"`
	EvaluationInterval int         `json:"evaluation_interval_seconds"`
	CorrelationWindow  int         `json:"correlation_window_minutes"`
	DedupStrategy      string      `json:"dedup_strategy"`
	EscalationRules    []string    `json:"escalation_rules"`
	SuppressAfterCount int         `json:"suppress_after_count"`
	NotifyChannels     []string    `json:"notify_channels"`
}

// (#153 R61) swap/read of this global was unsynchronized (data race on
// concurrent admin GET/PUT); all access now under this mutex.
var alertEvalConfigMu sync.RWMutex
var globalAlertEvaluationConfig = &AlertEvaluationConfig{
	AlertRules: []AlertRule{
		{Name: "brute_force", Condition: "failed_logins > 10 in 5m", Severity: "high", Channel: "siem"},
		{Name: "privilege_escalation", Condition: "role_change_without_approval", Severity: "critical", Channel: "webhook"},
	},
	EvaluationInterval: 60,
	CorrelationWindow:  30,
	DedupStrategy:      "fingerprint",
	EscalationRules:    []string{"notify_manager_after_3", "page_oncall_after_5"},
	SuppressAfterCount: 10,
	NotifyChannels:     []string{"webhook", "email", "siem"},
}

// alertEvalConfigDBID is the singleton row ID in audit_alert_eval_config.
const alertEvalConfigDBID = "global"

// loadAlertEvaluationConfig returns the DB-persisted config when available
// (Task-C), falling back to the in-memory default otherwise. Returns a
// COPY safe to serialize outside the lock.
func (s *HTTPServer) loadAlertEvaluationConfig(r *http.Request) *AlertEvaluationConfig {
	if s.memMapRepo2 == nil {
		return snapshotAlertEvalConfig()
	}
	// (#459 R251) singleton row keyed "global": O(1) primary-key read
	// (was: full-table ListJSON then rows[0]).
	row, err := s.memMapRepo2.GetJSON(r.Context(), "audit_alert_eval_config", alertEvalConfigDBID)
	if err != nil || row == nil {
		return snapshotAlertEvalConfig()
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return snapshotAlertEvalConfig()
	}
	var cfg AlertEvaluationConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return snapshotAlertEvalConfig()
	}
	return &cfg
}

func snapshotAlertEvalConfig() *AlertEvaluationConfig {
	alertEvalConfigMu.RLock()
	defer alertEvalConfigMu.RUnlock()
	cp := *globalAlertEvaluationConfig
	return &cp
}

// validateAlertEvalConfig enforces bounds so poison values (negative or
// zero intervals) can never be accepted and persisted to the singleton
// 'global' row shared by every replica (#153 R61).
func validateAlertEvalConfig(cfg *AlertEvaluationConfig) string {
	if cfg.EvaluationInterval < 1 || cfg.EvaluationInterval > 86400 {
		return "evaluation_interval_seconds must be 1..86400"
	}
	if cfg.CorrelationWindow < 1 || cfg.CorrelationWindow > 1440 {
		return "correlation_window_minutes must be 1..1440"
	}
	if cfg.SuppressAfterCount < 0 || cfg.SuppressAfterCount > 1000 {
		return "suppress_after_count must be 0..1000"
	}
	switch cfg.DedupStrategy {
	case "fingerprint", "exact", "none":
	default:
		return "dedup_strategy must be fingerprint, exact or none"
	}
	if len(cfg.AlertRules) > 100 {
		return "too many alert_rules"
	}
	for _, rule := range cfg.AlertRules {
		if len(rule.Name) > 128 || len(rule.Condition) > 512 || len(rule.Channel) > 64 {
			return "alert rule field too long"
		}
		switch rule.Severity {
		case "low", "medium", "high", "critical":
		default:
			return "alert rule severity must be low/medium/high/critical"
		}
	}
	if len(cfg.EscalationRules) > 100 || len(cfg.NotifyChannels) > 32 {
		return "too many escalation_rules/notify_channels"
	}
	for _, e := range cfg.EscalationRules {
		if len(e) > 256 {
			return "escalation rule too long"
		}
	}
	for _, c := range cfg.NotifyChannels {
		if len(c) > 64 {
			return "notify channel too long"
		}
	}
	return ""
}

func (s *HTTPServer) handleAlertEvaluationConfig(w http.ResponseWriter, r *http.Request) {
	// (#635 R46) the PUT mutation had no gate (echo-only config today,
	// but sibling config handlers are admin-gated - same canon).
	if r.Method == http.MethodPut && !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.loadAlertEvaluationConfig(r))
	case http.MethodPut:
		var cfg AlertEvaluationConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if msg := validateAlertEvalConfig(&cfg); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		alertEvalConfigMu.Lock()
		// (#58 R64, 4d38833ad sibling) snapshot for rollback: the global
		// used to be swapped BEFORE the persist whose error was discarded -
		// a failed PG write left memory and DB permanently divergent and a
		// restart resurrected the old config despite the 200.
		orig := globalAlertEvaluationConfig
		globalAlertEvaluationConfig = &cfg
		alertEvalConfigMu.Unlock()
		// Persist so config survives restarts and is shared across replicas.
		if s.memMapRepo2 != nil {
			raw, _ := json.Marshal(&cfg)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			if err := s.memMapRepo2.StoreJSON(r.Context(), "audit_alert_eval_config", alertEvalConfigDBID, m); err != nil {
				alertEvalConfigMu.Lock()
				// (#637 R47) blind restore clobbered a concurrent PUT's
				// committed swap: roll back only if the live pointer is
				// still THIS request's config.
				if globalAlertEvaluationConfig == &cfg {
					globalAlertEvaluationConfig = orig
				}
				alertEvalConfigMu.Unlock()
				writeJSONError(w, http.StatusServiceUnavailable, "failed to persist alert evaluation config")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
