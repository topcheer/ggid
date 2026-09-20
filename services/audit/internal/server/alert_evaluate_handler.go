package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

// POST /api/v1/audit/alerts/evaluate — manually trigger alert rule evaluation.
// Body: {"rule_id": "...", "time_range": "1h", "tenant_id": "..."}
// Returns triggered alerts with details.
// (#513 R298) mirror the ITDR twin bound (itdr_handler.go: d <= 168h):
// "876000h" used to pass and forced a ~100-year full-history scan per
// request. Invalid/out-of-range falls back to 1h like the twin.
func parseEvalWindow(s string) time.Duration {
	dur, err := time.ParseDuration(s)
	if err != nil || dur <= 0 || dur > 168*time.Hour {
		return time.Hour
	}
	return dur
}

func (s *HTTPServer) handleAlertEvaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		RuleID    string `json:"rule_id"`
		TimeRange string `json:"time_range"`
		TenantID  string `json:"tenant_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// SECURITY (R18 P1): tenant from verified header — body tenant_id
	// previously allowed cross-tenant audit event access.
	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	if req.TimeRange == "" {
		req.TimeRange = "1h"
	}
	dur := parseEvalWindow(req.TimeRange)

	since := time.Now().UTC().Add(-dur)
	var triggered []map[string]any

	if req.RuleID != "" {
		// Evaluate specific rule
		rules := s.getAnomalyRules(r.Context())
		for _, rule := range rules {
			ruleID, _ := rule["id"].(string)
			if ruleID != req.RuleID {
				continue
			}
			alert, evalErr := s.evaluateRule(r, rule, tenantID, since)
			if evalErr != nil {
				// (#469 R262) detection fail-closed on store outage.
				writeJSONError(w, http.StatusInternalServerError, "alert evaluation unavailable")
				return
			}
			if alert != nil {
				triggered = append(triggered, alert)
			}
			break
		}
	} else {
		// Evaluate all rules
		rules := s.getAnomalyRules(r.Context())
		for _, rule := range rules {
			alert, evalErr := s.evaluateRule(r, rule, tenantID, since)
			if evalErr != nil {
				// (#469 R262) detection fail-closed on store outage.
				writeJSONError(w, http.StatusInternalServerError, "alert evaluation unavailable")
				return
			}
			if alert != nil {
				triggered = append(triggered, alert)
			}
		}
	}

	if triggered == nil {
		triggered = []map[string]any{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"rule_id":      req.RuleID,
		"time_range":   req.TimeRange,
		"evaluated_at": time.Now().UTC().Format(time.RFC3339),
		"total":        len(triggered),
		"alerts":       triggered,
	})
}

// evaluateRule evaluates a single anomaly rule against recent events.
// (#469 R262) returns an error when the underlying event query fails - the
// old nil-on-error shape was a detection fail-open (rule silently not
// evaluated during a DB outage).
func (s *HTTPServer) evaluateRule(r *http.Request, rule map[string]any, tenantID uuid.UUID, since time.Time) (map[string]any, error) {
	action, _ := rule["action"].(string)
	// (#992 R70) rules read back from JSONB decode numbers as float64:
	// the plain .(int) assertion ALWAYS failed, silently resetting every
	// configured threshold/window to the 5/5 default (floods for wide
	// rules, missed incidents for sensitive ones). amGetInt accepts
	// int/int64/float64 - same migration detectAnomalies already made.
	threshold := amGetInt(rule, "threshold")
	windowMins := amGetInt(rule, "window_minutes")
	if threshold == 0 {
		threshold = 5
	}
	if windowMins == 0 {
		windowMins = 5
	}

	windowStart := time.Now().UTC().Add(-time.Duration(windowMins) * time.Minute)
	if since.After(windowStart) {
		windowStart = since
	}

	events, _, err := s.svc.ListEvents(r.Context(), domain.ListFilter{
		TenantID:  tenantID,
		Action:    action,
		StartTime: &windowStart,
	}, 1, threshold+10)
	if err != nil {
		return nil, err
	}

	if len(events) >= threshold {
		alert := map[string]any{
			"rule_id":      rule["id"],
			"rule_name":    rule["name"],
			"severity":     rule["severity"],
			"tenant_id":    tenantID.String(), // dispatchAlert scopes delivery by this key
			"count":        len(events),
			"threshold":    threshold,
			"window_mins":  windowMins,
			"action":       action,
			"triggered_at": time.Now().UTC().Format(time.RFC3339),
			"message":      formatAlertMessage(len(events), action, windowMins, threshold),
		}
		s.dispatchAlert(alert)
		return alert, nil
	}

	return nil, nil
}

func formatAlertMessage(count int, action string, windowMins, threshold int) string {
	return fmt.Sprintf("%d '%s' events in %d minutes (threshold: %d)", count, action, windowMins, threshold)
}
