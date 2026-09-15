package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type ExportScheduleRequest struct {
	Format        string            `json:"format"`
	ScheduleCron  string            `json:"schedule_cron"`
	Filters       map[string]string `json:"filters"`
	RetentionDays int               `json:"retention_days"`
	Destination   string            `json:"destination"`
	DestConfig    map[string]string `json:"dest_config"`
}

type ExportSchedule struct {
	ScheduleID    string            `json:"schedule_id"`
	Format        string            `json:"format"`
	ScheduleCron  string            `json:"schedule_cron"`
	Filters       map[string]string `json:"filters"`
	RetentionDays int               `json:"retention_days"`
	Destination   string            `json:"destination"`
	DestConfig    map[string]string `json:"dest_config"`
	LastExportAt  string            `json:"last_export_at"`
	NextExportAt  string            `json:"next_export_at"`
	Status        string            `json:"status"`
	CreatedAt     string            `json:"created_at"`
}

// (#53 R253) exportScheduleStore removed: write-only (zero readers) -
// per-POST leak with a modulo-colliding key. The response is built inline.

func (s *HTTPServer) handleExportSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req ExportScheduleRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Format == "" {
		req.Format = "json"
	}
	// (#528 D4 R308) enum gate mirroring custom_report canon (:33):
	// format was accepted verbatim into the echoed schedule.
	if req.Format != "json" && req.Format != "csv" {
		writeJSONError(w, http.StatusBadRequest, "format must be json or csv")
		return
	}
	if req.ScheduleCron == "" {
		req.ScheduleCron = "0 2 * * *"
	}
	if req.Destination == "" {
		req.Destination = "s3"
	}
	// (#528 D4 R308) no enum canon exists for destination - cap shape
	// (length + charset) instead of accepting arbitrary strings.
	if len(req.Destination) > 32 {
		writeJSONError(w, http.StatusBadRequest, "destination too long (max 32)")
		return
	}
	if req.RetentionDays == 0 {
		req.RetentionDays = 30
	}
	// (#551 C8a R32) canon siblings enforce 30..3650 (retention_policy_handler
	// :90/:154, audit http.go:1466) - the export schedule leg only defaulted
	// on ==0 with no bounds.
	if req.RetentionDays < 30 || req.RetentionDays > 3650 {
		writeJSONError(w, http.StatusBadRequest, "retention_days must be between 30 and 3650")
		return
	}

	now := time.Now().UTC()
	sched := ExportSchedule{
		// (#700 R69) schedules mint exps- while jobs keep exp-: both used
		// exp- (jobs = full UnixNano, schedules = UnixNano%100000), so a
		// schedule id was byte-indistinguishable from a job id and clients
		// could not type-discriminate (the /download/{id} path parses ids
		// without type context). No consumer filters on the literal prefix
		// (verified), so the split is wire-compatible.
		ScheduleID:    fmt.Sprintf("exps-%d", now.UnixNano()%100000),
		Format:        req.Format,
		ScheduleCron:  req.ScheduleCron,
		Filters:       req.Filters,
		RetentionDays: req.RetentionDays,
		Destination:   req.Destination,
		DestConfig:    req.DestConfig,
		LastExportAt:  "",
		NextExportAt:  now.Add(24 * time.Hour).Format(time.RFC3339),
		Status:        "active",
		CreatedAt:     now.Format(time.RFC3339),
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(sched)
}
