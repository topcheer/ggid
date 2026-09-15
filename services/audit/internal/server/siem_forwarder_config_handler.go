package httpserver

import (
	"encoding/json"
	"net/http"
)

type SIEMDestination struct {
	SIEMType      string `json:"siem_type"`
	Protocol      string `json:"protocol"`
	Host          string `json:"host"`
	Auth          string `json:"auth"`
	Format        string `json:"format"`
	BatchSize     int    `json:"batch_size"`
	FlushInterval int    `json:"flush_interval_seconds"`
}

type SIEMForwarderConfig struct {
	Destinations []SIEMDestination `json:"destinations"`
	FilterRules  []string          `json:"filter_rules"`
	RetryPolicy  struct {
		MaxRetries  int `json:"max_retries"`
		BackoffSecs int `json:"backoff_seconds"`
	} `json:"retry_policy"`
	CircuitBreaker struct {
		Enabled          bool `json:"enabled"`
		FailureThreshold int  `json:"failure_threshold"`
		ResetTimeoutSecs int  `json:"reset_timeout_seconds"`
	} `json:"circuit_breaker"`
	HealthCheckIntervalSecs int `json:"health_check_interval_seconds"`
}

func (s *HTTPServer) handleSIEMForwarderConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		result := SIEMForwarderConfig{}
		result.Destinations = []SIEMDestination{
			{SIEMType: "splunk", Protocol: "hec", Host: "https://splunk.example.com:8088", Auth: "token", Format: "json", BatchSize: 100, FlushInterval: 5},
			{SIEMType: "elastic", Protocol: "elasticsearch", Host: "https://elastic.example.com:9200", Auth: "api_key", Format: "ecs", BatchSize: 500, FlushInterval: 10},
			{SIEMType: "datadog", Protocol: "logs_api", Host: "https://http-intake.logs.datadoghq.com", Auth: "api_key", Format: "json", BatchSize: 200, FlushInterval: 5},
		}
		result.FilterRules = []string{"include:type=security", "include:type=auth", "exclude:severity=debug", "include:tenant_id!=null"}
		result.RetryPolicy.MaxRetries = 5
		result.RetryPolicy.BackoffSecs = 30
		result.CircuitBreaker.Enabled = true
		result.CircuitBreaker.FailureThreshold = 10
		result.CircuitBreaker.ResetTimeoutSecs = 60
		result.HealthCheckIntervalSecs = 30
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		// (#643 R49) sibling config PUTs are admin-gated (#635 canon);
		// #639 added validation here but not the gate.
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req SIEMForwarderConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#639 R48) zero validation answered "updated" for anything;
		// #628 canon bounds (zero batch/flush on a destination would
		// busy-loop a real forwarder the moment this config is wired).
		for _, d := range req.Destinations {
			if d.BatchSize < 1 || d.BatchSize > 10000 {
				writeJSONError(w, http.StatusBadRequest, "destination batch_size must be within 1..10000")
				return
			}
			if d.FlushInterval < 1 || d.FlushInterval > 3600 {
				writeJSONError(w, http.StatusBadRequest, "destination flush_interval_seconds must be within 1..3600")
				return
			}
		}
		if req.RetryPolicy.MaxRetries < 0 || req.RetryPolicy.MaxRetries > 20 {
			writeJSONError(w, http.StatusBadRequest, "max_retries must be within 0..20")
			return
		}
		if req.RetryPolicy.BackoffSecs < 1 || req.RetryPolicy.BackoffSecs > 600 {
			writeJSONError(w, http.StatusBadRequest, "backoff_seconds must be within 1..600")
			return
		}
		// (#715 R74 sa-39 P2-3) same-struct fields the #639 bounds missed:
		// zero/negative circuit-breaker and health-check values answered
		// "updated" while the four fields above were bounded.
		if req.CircuitBreaker.FailureThreshold < 1 || req.CircuitBreaker.FailureThreshold > 1000 {
			writeJSONError(w, http.StatusBadRequest, "circuit_breaker.failure_threshold must be within 1..1000")
			return
		}
		if req.CircuitBreaker.ResetTimeoutSecs < 1 || req.CircuitBreaker.ResetTimeoutSecs > 86400 {
			writeJSONError(w, http.StatusBadRequest, "circuit_breaker.reset_timeout_seconds must be within 1..86400")
			return
		}
		if req.HealthCheckIntervalSecs < 1 || req.HealthCheckIntervalSecs > 86400 {
			writeJSONError(w, http.StatusBadRequest, "health_check_interval_seconds must be within 1..86400")
			return
		}
		if len(req.Destinations) > 50 {
			writeJSONError(w, http.StatusBadRequest, "too many destinations (max 50)")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
