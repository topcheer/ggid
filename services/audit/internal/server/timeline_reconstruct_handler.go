package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

type TimelineEvent struct {
	Timestamp string `json:"timestamp"`
	EventType string `json:"event_type"`
	Source    string `json:"source"`
	Severity  string `json:"severity"`
	Detail    string `json:"detail"`
}

type GapDetected struct {
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
	Duration  string `json:"duration"`
	Severity  string `json:"severity"`
}

type AnomalyWindow struct {
	WindowStart string   `json:"window_start"`
	WindowEnd   string   `json:"window_end"`
	AnomalyType string   `json:"anomaly_type"`
	Score       float64  `json:"score"`
	EventTypes  []string `json:"event_types"`
}

type TimelineResult struct {
	UserID           string          `json:"user_id,omitempty"`
	SessionID        string          `json:"session_id,omitempty"`
	OrderedEvents    []TimelineEvent `json:"ordered_events"`
	CorrelationChain []string        `json:"correlation_chain"`
	GapsDetected     []GapDetected   `json:"gaps_detected"`
	AnomalyWindows   []AnomalyWindow `json:"anomaly_windows"`
	EventCount       int             `json:"event_count"`
	ReconstructedAt  string          `json:"reconstructed_at"`
}

type TimelineRequest struct {
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

// (//53 R253) timelineStore removed: write-only (zero Load/Range readers
// service-wide) - a per-POST leak keyed by client-controlled user:session.
// The response payload is built inline; the store was decorative.

func (s *HTTPServer) handleTimelineReconstruct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req TimelineRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// (#909 R42) forensics surface: the old body returned the same
	// fabricated 2025-01-15 script (including an invented
	// "privilege_escalation_attempt" anomaly window) for ANY input -
	// investigators responded to events that never happened. Rebuild
	// from the real event store instead (aggregation_handler pattern).
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "invalid tenant context")
		return
	}
	// session-scoped reconstruction is not backed by ListFilter yet;
	// answer honestly instead of silently ignoring the filter.
	if req.SessionID != "" {
		writeJSONError(w, http.StatusNotImplemented, "session_id-scoped timeline reconstruction not implemented")
		return
	}

	to := time.Now().UTC()
	from := to.Add(-24 * time.Hour)
	if req.StartTime != "" {
		t, err := time.Parse(time.RFC3339, req.StartTime)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid start_time (RFC3339 required)")
			return
		}
		from = t
	}
	if req.EndTime != "" {
		t, err := time.Parse(time.RFC3339, req.EndTime)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid end_time (RFC3339 required)")
			return
		}
		to = t
	}
	filter := domain.ListFilter{
		TenantID:  tenantID,
		StartTime: &from,
		EndTime:   &to,
		OrderBy:   "created_at",
	}
	if req.UserID != "" {
		uid, err := uuid.Parse(req.UserID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		filter.ActorID = &uid
	}
	// (#909 R43) ListEvents silently clamps pageSize>500 to 50, so the old
	// single call with 10000 only ever fetched the first page. Traverse
	// pages of 500 until the repo-reported total is reached (or the
	// 10000-event sanity cap), keeping the reconstruction complete.
	// Every page INCLUDING the first uses fetchPageSize so offsets line up.
	const (
		fetchPageSize = 500
		maxTimeline   = 10000
	)
	events, total, err := s.svc.ListEvents(r.Context(), filter, 1, fetchPageSize)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	for page := 2; len(events) < maxTimeline && len(events) < total; page++ {
		pageSize := fetchPageSize
		if len(events)+pageSize > maxTimeline {
			pageSize = maxTimeline - len(events)
		}
		more, t, err := s.svc.ListEvents(r.Context(), filter, page, pageSize)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		total = t
		events = append(events, more...)
		if len(more) < pageSize {
			break
		}
	}

	ordered := make([]TimelineEvent, 0, len(events))
	chain := make([]string, 0, len(events))
	for _, e := range events {
		severity := "info"
		if e.Result == domain.ResultFailure || e.Result == domain.ResultDenied {
			severity = "warning"
		}
		detail := e.Action
		if e.ResourceName != "" {
			detail = e.Action + " " + e.ResourceName
		}
		ordered = append(ordered, TimelineEvent{
			Timestamp: e.CreatedAt.UTC().Format(time.RFC3339),
			EventType: e.Action,
			Source:    e.ResourceType,
			Severity:  severity,
			Detail:    detail,
		})
		chain = append(chain, e.Action)
	}
	// GapsDetected/AnomalyWindows are derived analytics with no real
	// computation yet - empty arrays, never fabricated defaults.
	writeJSON(w, http.StatusOK, TimelineResult{
		UserID:           req.UserID,
		SessionID:        req.SessionID,
		OrderedEvents:    ordered,
		CorrelationChain: chain,
		GapsDetected:     []GapDetected{},
		AnomalyWindows:   []AnomalyWindow{},
		EventCount:       len(ordered),
		ReconstructedAt:  time.Now().UTC().Format(time.RFC3339),
	})
}
