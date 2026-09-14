package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/auth/internal/service"
)

var rotSvc = service.NewRotationScheduler()

func (h *Handler) handleRotationRoute(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if strings.HasSuffix(path, "/rotation") {
		h.handleRotationSchedule(w, r)
		return
	}
	if strings.HasSuffix(path, "/rotation/execute") {
		h.handleRotationExecute(w, r)
		return
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (h *Handler) handleRotationSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	id := parts[len(parts)-2]
	var policy service.RotationPolicy
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// (#668 R57) zero validation made IntervalDays<=0 permanently overdue
	// (NextDue <= now on every check) while ExecuteRotation kept answering
	// Success:true recomputing the same negative interval - the enforcement
	// face lied both ways. Sibling canon: TAP #573 floor+ceiling.
	if policy.IntervalDays < 1 || policy.IntervalDays > 3650 {
		writeError(w, http.StatusBadRequest, "interval_days must be within 1..3650")
		return
	}
	if policy.NotifyBeforeDays < 0 || policy.NotifyBeforeDays > policy.IntervalDays {
		writeError(w, http.StatusBadRequest, "notify_before_days must be within 0..interval_days")
		return
	}
	sched := rotSvc.ScheduleRotation(id, policy)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(sched)
}

func (h *Handler) handleRotationDue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	due := rotSvc.CheckDueRotations()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(due)
}

func (h *Handler) handleRotationExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	id := parts[len(parts)-2]
	result := rotSvc.ExecuteRotation(id)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}
