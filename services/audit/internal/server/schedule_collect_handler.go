package httpserver

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

// collectSchedule defines a recurring evidence collection schedule.
type collectSchedule struct {
	ID         string   `json:"id"`
	TenantID   string   `json:"tenant_id,omitempty"` // (#614 R39) owner; empty = platform-seeded legacy
	Framework  string   `json:"framework"`
	Frequency  string   `json:"frequency"` // daily, weekly, monthly
	ControlIDs []string `json:"control_ids"`
	Status     string   `json:"status"` // active, paused, completed
	NextRun    string   `json:"next_run"`
	LastRun    string   `json:"last_run,omitempty"`
	CreatedAt  string   `json:"created_at"`
	AutoUpload bool     `json:"auto_upload"`
}

var collectScheduleStore = struct {
	sync.RWMutex
	schedules map[string]*collectSchedule
}{schedules: make(map[string]*collectSchedule)}

// POST /api/v1/audit/compliance/schedule-collect — create a collection schedule
// GET  /api/v1/audit/compliance/schedule-collect — list schedules
// DELETE /api/v1/audit/compliance/schedule-collect?id=X — delete a schedule
func (s *HTTPServer) handleScheduleCollect(w http.ResponseWriter, r *http.Request) {
	// (#614 R39) zero-tenant-gate outlier (siblings correlation_rules /
	// alert_config / evidence_package all gate): caller tenant required
	// (platform:admin bypass), stamped on write, filtered on read,
	// delete ownership-checked.
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}

	switch r.Method {
	case http.MethodPost:
		var req struct {
			Framework  string   `json:"framework"`
			Frequency  string   `json:"frequency"`
			ControlIDs []string `json:"control_ids"`
			AutoUpload bool     `json:"auto_upload"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Framework == "" {
			req.Framework = "soc2"
		}
		// (R482 sa-50 F4) the evidence-package twin 400s on an unknown
		// framework; this face silently accepted any string.
		switch req.Framework {
		case "soc2", "gdpr", "hipaa":
		default:
			writeJSONError(w, http.StatusBadRequest, "framework must be soc2, gdpr, or hipaa")
			return
		}

		validFreqs := map[string]bool{"daily": true, "weekly": true, "monthly": true}
		if !validFreqs[req.Frequency] {
			// (R482) silent normalization to "weekly" hid typos; reject
			// instead so schedulers notice the misspelling.
			writeJSONError(w, http.StatusBadRequest, "frequency must be daily, weekly, or monthly")
			return
		}
		if len(req.ControlIDs) == 0 {
			req.ControlIDs = []string{"CC1.1", "CC2.1", "CC6.1", "CC7.1"}
		}
		// (R482) bounds: 1MB body otherwise landed wholesale into the
		// in-memory store + per-tenant growth was unbounded.
		if len(req.ControlIDs) > 100 {
			writeJSONError(w, http.StatusBadRequest, "control_ids allows at most 100 entries")
			return
		}
		for _, cid := range req.ControlIDs {
			if len(cid) == 0 || len(cid) > 64 {
				writeJSONError(w, http.StatusBadRequest, "control_id entries must be 1-64 chars")
				return
			}
		}

		// Compute next run time
		now := time.Now().UTC()
		var nextRun time.Time
		switch req.Frequency {
		case "daily":
			nextRun = now.Add(24 * time.Hour)
		case "weekly":
			nextRun = now.Add(7 * 24 * time.Hour)
		case "monthly":
			nextRun = now.AddDate(0, 1, 0)
		}

		sched := &collectSchedule{
			ID:         uuid.New().String(),
			TenantID:   callerTenant,
			Framework:  req.Framework,
			Frequency:  req.Frequency,
			ControlIDs: req.ControlIDs,
			Status:     "active",
			NextRun:    nextRun.Format(time.RFC3339),
			AutoUpload: req.AutoUpload,
			CreatedAt:  now.Format(time.RFC3339),
		}

		collectScheduleStore.Lock()
		// (R482) per-tenant cap: the store is in-memory and only DELETE
		// recovers entries; without a cap a tenant grows it without bound.
		perTenant := 0
		for _, s := range collectScheduleStore.schedules {
			if s.TenantID == callerTenant {
				perTenant++
			}
		}
		if perTenant >= 100 {
			collectScheduleStore.Unlock()
			writeJSONError(w, http.StatusBadRequest, "tenant already has the maximum 100 schedules")
			return
		}
		collectScheduleStore.schedules[sched.ID] = sched
		collectScheduleStore.Unlock()

		writeJSON(w, http.StatusCreated, sched)

	case http.MethodGet:
		collectScheduleStore.RLock()
		result := []*collectSchedule{}
		for _, sched := range collectScheduleStore.schedules {
			// (#614 R39) tenant-scoped read; platform admin sees all.
			if !isPlatform && sched.TenantID != callerTenant {
				continue
			}
			result = append(result, sched)
		}
		collectScheduleStore.RUnlock()

		// Sort by next run
		sort.Slice(result, func(i, j int) bool {
			return result[i].NextRun < result[j].NextRun
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"schedules":    result,
			"total":        len(result),
			"active_count": countActive(result),
		})

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id query parameter is required")
			return
		}

		collectScheduleStore.Lock()
		sched, exists := collectScheduleStore.schedules[id]
		// (#614 R39) cross-tenant delete must 404, not delete.
		if exists && !isPlatform && sched.TenantID != callerTenant {
			exists = false
		}
		if exists {
			delete(collectScheduleStore.schedules, id)
		}
		collectScheduleStore.Unlock()

		if !exists {
			writeJSONError(w, http.StatusNotFound, "schedule not found")
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"deleted": true,
			"id":      id,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func countActive(schedules []*collectSchedule) int {
	count := 0
	for _, s := range schedules {
		if s.Status == "active" {
			count++
		}
	}
	return count
}
