package httpserver

import (
	"encoding/json"
	"net/http"
)

type ExportJob struct {
	Name        string `json:"name"`
	Cron        string `json:"cron"`
	Format      string `json:"format"`
	Filters     string `json:"filters"`
	Retention   int    `json:"retention_days"`
	Destination string `json:"destination"`
}

type ExportScheduleConfig struct {
	Jobs          []ExportJob `json:"jobs"`
	MaxConcurrent int         `json:"max_concurrent"`
	RetryPolicy   struct {
		MaxRetries  int `json:"max_retries"`
		BackoffMins int `json:"backoff_minutes"`
	} `json:"retry_policy"`
	Notification struct {
		OnSuccess bool   `json:"on_success"`
		OnFailure bool   `json:"on_failure"`
		Channel   string `json:"channel"`
	} `json:"notification"`
}

func (s *HTTPServer) handleExportScheduleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		result := ExportScheduleConfig{
			Jobs: []ExportJob{
				{Name: "weekly_audit_export", Cron: "0 2 * * 0", Format: "csv", Filters: "type=security", Retention: 90, Destination: "s3://audit-bucket/weekly/"},
				{Name: "monthly_compliance", Cron: "0 0 1 * *", Format: "parquet", Filters: "type=compliance", Retention: 365, Destination: "s3://compliance/monthly/"},
				{Name: "daily_auth_log", Cron: "0 1 * * *", Format: "json", Filters: "type=auth", Retention: 30, Destination: "https://siem.example.com/ingest"},
			},
			MaxConcurrent: 3,
		}
		result.RetryPolicy.MaxRetries = 3
		result.RetryPolicy.BackoffMins = 5
		result.Notification.OnSuccess = false
		result.Notification.OnFailure = true
		result.Notification.Channel = "webhook:ops-alerts"
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		// (#643 R49) gate + zero validation fixed: gate mirrors the #635
		// canon; basic bounds below.
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req ExportScheduleConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#645 R50) #643 added the gate; the promised bounds follow the
		// #639 canon (zero concurrency / unbounded retries).
		if req.MaxConcurrent < 1 || req.MaxConcurrent > 100 {
			writeJSONError(w, http.StatusBadRequest, "max_concurrent must be within 1..100")
			return
		}
		if req.RetryPolicy.MaxRetries < 0 || req.RetryPolicy.MaxRetries > 20 {
			writeJSONError(w, http.StatusBadRequest, "max_retries must be within 0..20")
			return
		}
		if req.RetryPolicy.BackoffMins < 1 || req.RetryPolicy.BackoffMins > 1440 {
			writeJSONError(w, http.StatusBadRequest, "backoff_minutes must be within 1..1440")
			return
		}
		if len(req.Jobs) > 200 {
			writeJSONError(w, http.StatusBadRequest, "too many jobs (max 200)")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
