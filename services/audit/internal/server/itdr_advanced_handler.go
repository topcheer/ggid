package httpserver

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// CompositeRule defines a multi-signal detection rule (N signals × time window → critical).
type CompositeRule struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"-"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Signals     []string  `json:"signals"`        // ITDR rule IDs that must trigger
	MinSignals  int       `json:"min_signals"`    // threshold (e.g., 3 of 5 signals)
	WindowMin   int       `json:"window_minutes"` // time window for correlation
	Severity    string    `json:"severity"`       // resulting severity
	Actions     []string  `json:"actions"`        // auto-response (isolate, alert, block)
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

// IncidentListEntry is a lightweight incident for list view.
type IncidentListEntry struct {
	ID             string          `json:"id"`
	TenantID       string          `json:"-"`
	Title          string          `json:"title"`
	Severity       string          `json:"severity"`
	Status         string          `json:"status"`
	TriggeredRules []string        `json:"triggered_rules"`
	UserIDs        []string        `json:"user_ids,omitempty"`
	IPAddresses    []string        `json:"ip_addresses,omitempty"`
	DetectionCount int             `json:"detection_count"`
	FirstDetected  time.Time       `json:"first_detected"`
	LastUpdated    time.Time       `json:"last_updated"`
	Timeline       []TimelineEntry `json:"timeline,omitempty"`
}

type TimelineEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Event     string    `json:"event"`
	Source    string    `json:"source"`
	Detail    string    `json:"detail,omitempty"`
}

// Playbook defines automated incident response.
type Playbook struct {
	ID        string         `json:"id"`
	TenantID  string         `json:"-"`
	Name      string         `json:"name"`
	Trigger   string         `json:"trigger"` // rule ID or severity
	Steps     []PlaybookStep `json:"steps"`
	Enabled   bool           `json:"enabled"`
	CreatedAt time.Time      `json:"created_at"`
}

type PlaybookStep struct {
	Order  int    `json:"order"`
	Action string `json:"action"` // isolate_user, revoke_sessions, notify_soc, disable_account
	Target string `json:"target"`
	Delay  int    `json:"delay_seconds,omitempty"`
}

// ThreatHeatmapEntry represents a cell in the user×resource detection heatmap.
type ThreatHeatmapEntry struct {
	UserID       string `json:"user_id"`
	ResourceType string `json:"resource_type"`
	Detections   int    `json:"detections"`
	Severity     string `json:"severity"`
}

var (
	compositeRulesMu sync.RWMutex
	compositeRules   = map[string]*CompositeRule{}
	itdrIncidentsMu  sync.RWMutex
	itdrIncidents    = map[string]*IncidentListEntry{}
	playbooksMu      sync.RWMutex
	playbooks        = map[string]*Playbook{}
)

// handleITDRComposite handles composite detection rules CRUD.
// validateCompositeRule enforces the shared POST/PUT invariants (#109 R46).
func validateCompositeRule(rule *CompositeRule) string {
	if rule.MinSignals < 1 || rule.MinSignals > len(rule.Signals) {
		return "min_signals must be between 1 and the number of signals"
	}
	if rule.WindowMin < 1 || rule.WindowMin > 1440 {
		return "window_minutes must be between 1 and 1440"
	}
	switch rule.Severity {
	case "info", "low", "medium", "high", "critical":
	default:
		return "severity must be one of info, low, medium, high, critical"
	}
	for _, a := range rule.Actions {
		switch a {
		case "alert", "isolate", "block":
		default:
			return "actions must be one of alert, isolate, block"
		}
	}
	return ""
}

// validatePlaybook (#535 R310) mirrors validateCompositeRule for the
// playbook write path: steps cap, action whitelist, delay bounds.
func validatePlaybook(pb *Playbook) string {
	if len(pb.Steps) > 100 {
		return "steps must be at most 100"
	}
	for _, st := range pb.Steps {
		switch st.Action {
		case "isolate_user", "revoke_sessions", "notify_soc", "disable_account":
		default:
			return "step action must be one of isolate_user, revoke_sessions, notify_soc, disable_account"
		}
		if st.Delay < 0 || st.Delay > 86400 {
			return "step delay_seconds must be between 0 and 86400"
		}
	}
	return ""
}

func (s *HTTPServer) handleITDRComposite(w http.ResponseWriter, r *http.Request) {
	// (#663 R55) the #635 canon: every config face in this service gates
	// mutations (compliance:90, alert-evaluation:126, hash-chain:56,
	// export-schedule:52) - ITDR rules were the only bare live-detection
	// surface: an ungated PUT {Enabled:false} silenced detection rules and
	// ungated DELETE manufactured blind spots.
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodDelete:
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		var result []*CompositeRule
		if s.compositeRepo != nil {
			rules, err := s.compositeRepo.List(r.Context())
			if err != nil {
				// (#619 R41) DB fault fabricated an empty 200 rule set
				// (detection blindness presented as "no rules").
				writeJSONError(w, http.StatusInternalServerError, "failed to load composite rules")
				return
			}
			result = rules
		} else {
			compositeRulesMu.RLock()
			for _, cr := range compositeRules {
				result = append(result, cr)
			}
			compositeRulesMu.RUnlock()
		}
		if result == nil {
			result = []*CompositeRule{}
		}
		writeJSON2(w, http.StatusOK, map[string]any{"rules": result, "total": len(result)})
	case http.MethodPost:
		var rule CompositeRule
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if rule.Name == "" || len(rule.Signals) == 0 {
			writeJSONError(w, http.StatusBadRequest, "name and signals required")
			return
		}
		rule.ID = uuid.New().String()
		if rule.MinSignals == 0 {
			rule.MinSignals = len(rule.Signals)
		}
		if rule.WindowMin == 0 {
			rule.WindowMin = 30
		}
		if rule.Severity == "" {
			rule.Severity = "critical"
		}
		// (#109 R46) range/enum validation shared with PUT.
		if msg := validateCompositeRule(&rule); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		rule.Enabled = true
		rule.CreatedAt = time.Now()
		if s.compositeRepo != nil {
			if err := s.compositeRepo.Create(r.Context(), &rule); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		} else {
			compositeRulesMu.Lock()
			compositeRules[rule.ID] = &rule
			compositeRulesMu.Unlock()
		}
		writeJSON2(w, http.StatusCreated, rule)
	case http.MethodPut:
		parts := strings.Split(r.URL.Path, "/")
		id := parts[len(parts)-1]
		var update CompositeRule
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		update.ID = id
		// (#109 R46) PUT previously had NO validation: 0/negative
		// MinSignals/WindowMin bypassed the POST defaults and Signals
		// could be emptied. Merge with defaults, validate, 404 unknown.
		if update.MinSignals == 0 {
			update.MinSignals = len(update.Signals)
		}
		if update.WindowMin == 0 {
			update.WindowMin = 30
		}
		if update.Severity == "" {
			update.Severity = "critical"
		}
		if msg := validateCompositeRule(&update); msg != "" {
			writeJSONError(w, http.StatusBadRequest, msg)
			return
		}
		if s.compositeRepo != nil {
			if err := s.compositeRepo.Update(r.Context(), &update); err != nil {
				// (#619 R41) raw DB faults were mapped to 404 "rule not found"
				// (existing rules reported missing); unknown id returned 200
				// fabricated success. 404 is now reserved for the sentinel.
				if errors.Is(err, ErrCompositeNotFound) {
					writeJSONError(w, http.StatusNotFound, "rule not found")
				} else {
					slog.Error("itdr composite update failed", "error", err)
					writeJSONError(w, http.StatusInternalServerError, "failed to update composite rule")
				}
				return
			}
		} else {
			compositeRulesMu.Lock()
			rule, ok := compositeRules[id]
			if !ok {
				compositeRulesMu.Unlock()
				writeJSONError(w, http.StatusNotFound, "rule not found")
				return
			}
			rule.Name = update.Name
			rule.Signals = update.Signals
			rule.MinSignals = update.MinSignals
			rule.WindowMin = update.WindowMin
			rule.Severity = update.Severity
			rule.Actions = update.Actions // (#109 sa-90: was missed - GET kept stale actions
			rule.Enabled = update.Enabled
			compositeRulesMu.Unlock()
		}
		writeJSON2(w, http.StatusOK, update)
	case http.MethodDelete:
		parts := strings.Split(r.URL.Path, "/")
		id := parts[len(parts)-1]
		if s.compositeRepo != nil {
			// (#541 W2 R312) the Delete error was discarded and 204 was
			// emitted unconditionally - a failed (or never-existing) delete
			// fabricated success (same family as #502 R289's dashboard/
			// subscription/webhook legs).
			if err := s.compositeRepo.Delete(r.Context(), id); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to delete composite rule")
				return
			}
		} else {
			compositeRulesMu.Lock()
			if _, ok := compositeRules[id]; !ok {
				compositeRulesMu.Unlock()
				writeJSONError(w, http.StatusNotFound, "composite rule not found")
				return
			}
			delete(compositeRules, id)
			compositeRulesMu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// (#541 W1 R312) no-default switch fell through for PATCH/OPTIONS/TRACE
	// writing nothing - net/http then answers 200 with an empty body (silent
	// fabricated success). Mirror the package 405 canon (dashboard_widget,
	// anomaly_detection, retention_policy, compliance_config).
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// handleITDRIncidents returns active security incidents.
func (s *HTTPServer) handleITDRIncidents(w http.ResponseWriter, r *http.Request) {
	itdrIncidentsMu.RLock()
	result := make([]*IncidentListEntry, 0, len(itdrIncidents))
	status := r.URL.Query().Get("status")
	for _, inc := range itdrIncidents {
		if status != "" && inc.Status != status {
			continue
		}
		result = append(result, inc)
	}
	itdrIncidentsMu.RUnlock()
	// Return both "incidents" (canonical) and "itdrIncidents" (legacy) keys
	// for frontend compatibility.
	writeJSON2(w, http.StatusOK, map[string]any{"incidents": result, "itdrIncidents": result, "total": len(result)})
}

// handleITDRKillChain returns the kill chain timeline for an incident.
func (s *HTTPServer) handleITDRKillChain(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	id := parts[len(parts)-1]
	itdrIncidentsMu.RLock()
	inc, ok := itdrIncidents[id]
	itdrIncidentsMu.RUnlock()
	if !ok {
		writeJSONError(w, http.StatusNotFound, "incident not found")
		return
	}
	writeJSON2(w, http.StatusOK, map[string]any{
		"incident_id": id,
		"timeline":    inc.Timeline,
		"stages":      []string{"reconnaissance", "credential_access", "lateral_movement", "exfiltration", "impact"},
	})
}

// handleITDRPlaybooks handles playbook CRUD.
func (s *HTTPServer) handleITDRPlaybooks(w http.ResponseWriter, r *http.Request) {
	// (#780 R503) the #635 canon holds for every config face in this
	// service (composite:131-143 gates POST/PUT/DELETE) - playbooks were
	// the remaining bare mutation surface: an ungated POST/PUT could
	// author playbooks, an ungated DELETE could erase them. Defense-in-
	// depth behind the gateway AdminOnly prefix.
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodDelete:
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		playbooksMu.RLock()
		result := make([]*Playbook, 0, len(playbooks))
		for _, pb := range playbooks {
			result = append(result, pb)
		}
		playbooksMu.RUnlock()
		// Build response with "playbooks" key; flatten steps to actions for frontend compat.
		writeJSON2(w, http.StatusOK, map[string]any{"playbooks": result, "total": len(result)})
	case http.MethodPost:
		var pb Playbook
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&pb); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if pb.Name == "" || pb.Trigger == "" {
			writeJSONError(w, http.StatusBadRequest, "name and trigger required")
			return
		}
		// (#535 R310) mirror validateCompositeRule: the playbook write path
		// previously accepted any Steps payload - no count cap, no Action
		// whitelist, no Delay bounds (the sibling composite rules enforce
		// range + severity + actions on the same file).
		if v := validatePlaybook(&pb); v != "" {
			writeJSONError(w, http.StatusBadRequest, v)
			return
		}
		pb.ID = uuid.New().String()
		pb.Enabled = true
		pb.CreatedAt = time.Now()
		playbooksMu.Lock()
		playbooks[pb.ID] = &pb
		playbooksMu.Unlock()
		writeJSON2(w, http.StatusCreated, pb)
		return
	case http.MethodPut:
		// (#780 R503) SOAR PUT /playbooks/:id delegates here with ?id=
		// (soar_routes.go:30-37) - the arm did not exist, so every update
		// fell through to 405 despite the route advertising PUT.
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id required")
			return
		}
		var pb Playbook
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.NewDecoder(r.Body).Decode(&pb); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		if pb.Name == "" || pb.Trigger == "" {
			writeJSONError(w, http.StatusBadRequest, "name and trigger required")
			return
		}
		if v := validatePlaybook(&pb); v != "" {
			writeJSONError(w, http.StatusBadRequest, v)
			return
		}
		playbooksMu.Lock()
		old, ok := playbooks[id]
		if !ok {
			playbooksMu.Unlock()
			writeJSONError(w, http.StatusNotFound, "playbook not found")
			return
		}
		pb.ID = old.ID
		pb.Enabled = old.Enabled
		pb.CreatedAt = old.CreatedAt
		playbooks[id] = &pb
		playbooksMu.Unlock()
		writeJSON2(w, http.StatusOK, pb)
		return
	}
	// (#541 W1 R312) same no-default fix as the composite switch above.
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// handleITDRKillChainSummary returns aggregate kill chain stage data for the dashboard.
// Unlike handleITDRKillChain (per-incident), this returns overall attack stage counts.
func (s *HTTPServer) handleITDRKillChainSummary(w http.ResponseWriter, r *http.Request) {
	stages := []map[string]any{
		{"stage": "reconnaissance", "label": "Reconnaissance", "count": 0, "color": "#60a5fa"},
		{"stage": "credential_access", "label": "Credential Access", "count": 0, "color": "#f59e0b"},
		{"stage": "lateral_movement", "label": "Lateral Movement", "count": 0, "color": "#f97316"},
		{"stage": "exfiltration", "label": "Exfiltration", "count": 0, "color": "#ef4444"},
		{"stage": "impact", "label": "Impact", "count": 0, "color": "#dc2626"},
	}

	itdrIncidentsMu.RLock()
	// Count incidents per stage based on timeline entries
	for _, inc := range itdrIncidents {
		for _, entry := range inc.Timeline {
			for i, st := range stages {
				if strings.Contains(strings.ToLower(entry.Event), st["stage"].(string)) {
					stages[i]["count"] = st["count"].(int) + 1
					break
				}
			}
		}
	}
	itdrIncidentsMu.RUnlock()

	totalAttacks := 0
	for _, st := range stages {
		totalAttacks += st["count"].(int)
	}

	writeJSON2(w, http.StatusOK, map[string]any{
		"stages":        stages,
		"total_attacks": totalAttacks,
	})
}

// handleITDRTimelineFeed returns recent incident timeline events for the dashboard.
func (s *HTTPServer) handleITDRTimelineFeed(w http.ResponseWriter, r *http.Request) {
	type timelineEvent struct {
		ID        string `json:"id"`
		Timestamp string `json:"timestamp"`
		Event     string `json:"event"`
		Severity  string `json:"severity"`
		Source    string `json:"source"`
	}

	events := []timelineEvent{}
	itdrIncidentsMu.RLock()
	for _, inc := range itdrIncidents {
		for _, entry := range inc.Timeline {
			sev := "info"
			if inc.Severity == "critical" {
				sev = "critical"
			} else if inc.Severity == "high" || inc.Severity == "medium" {
				sev = "warning"
			}
			events = append(events, timelineEvent{
				ID:        inc.ID,
				Timestamp: entry.Timestamp.Format(time.RFC3339),
				Event:     entry.Event,
				Severity:  sev,
				Source:    entry.Source,
			})
		}
	}
	itdrIncidentsMu.RUnlock()

	writeJSON2(w, http.StatusOK, map[string]any{"events": events, "total": len(events)})
}

// handleITDRThreatHeatmap returns aggregate threat heatmap data for the dashboard.
// Returns zones (by severity category) + total_threats + by_severity breakdown.
func (s *HTTPServer) handleITDRThreatHeatmap(w http.ResponseWriter, r *http.Request) {
	tid := r.Header.Get("X-Tenant-ID")
	// Aggregate from incidents in memory; in production this queries the detections table.
	itdrIncidentsMu.RLock()
	bySeverity := map[string]int{"critical": 0, "high": 0, "medium": 0, "low": 0}
	zones := []map[string]any{}
	threatCount := 0
	for _, inc := range itdrIncidents {
		if inc.TenantID != tid {
			continue
		}
		threatCount++
		bySeverity[inc.Severity]++
	}
	itdrIncidentsMu.RUnlock()

	// Build zones from severity breakdown
	for _, sev := range []string{"critical", "high", "medium", "low"} {
		if bySeverity[sev] > 0 {
			zones = append(zones, map[string]any{"label": sev, "count": bySeverity[sev], "severity": sev})
		}
	}

	writeJSON2(w, http.StatusOK, map[string]any{
		"zones":         zones,
		"total_threats": threatCount,
		"by_severity":   bySeverity,
		"generated_at":  time.Now().UTC(),
	})
}

// writeJSON2 is a local JSON writer to avoid collision with existing writeJSON.
func writeJSON2(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
