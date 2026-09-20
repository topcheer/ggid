package httpserver

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

// SSEThreatEvent is the real-time threat event pushed via SSE to the console.
// Field names match the frontend ThreatEvent interface exactly.
type SSEThreatEvent struct {
	ID          string   `json:"id"`
	Severity    string   `json:"severity"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	SourceIP    string   `json:"source_ip"`
	Indicators  []string `json:"indicators"`
	Target      string   `json:"target"`
	Source      string   `json:"source"`
	CreatedAt   string   `json:"created_at"`
}

// handleThreatFeedStream is the SSE endpoint for real-time threat feed.
// GET /api/v1/audit/threat-feed/stream
//
// (#84 follow-up R38) NOTE: an earlier comment claimed the JWT was passed
// as a ?token= query param validated by the gateway - that is FALSE (the
// gateway's JWTAuth reads only the Authorization header and this path is
// not in publicPaths), so browser EventSource requests 401 at the gateway
// unless the caller adds credentials some other way (e.g. fetch-based
// streaming or a token cookie). The tenant now comes exclusively from the
// gateway-injected X-Tenant-ID header. The handler polls for new suspicious audit events and pushes
// them as SSE messages in the format:
//
//	data: {"id":"...","severity":"high","type":"brute_force",...}
func (s *HTTPServer) handleThreatFeedStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// (#84 R38) SECURITY: fail-closed tenant check - derive the tenant from
	// the gateway-injected X-Tenant-ID header (JWT-validated, client value
	// stripped at the gateway), exactly like the R11 P0 fix on the sibling
	// handleThreatFeed. The query param is IGNORED: the gateway's rewrite
	// only fires for tenant-bearing JWTs (no-tenant JWTs passed the client
	// value verbatim) and direct :8072 access bypassed it entirely - both
	// let a caller stream another tenant's events. MUST run before the SSE
	// headers/body are written, otherwise the 403 can no longer be sent.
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

	// SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// CORS: same controlled-origin policy as the audit SSE stream.
	if origin := r.Header.Get("Origin"); origin != "" {
		if isAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
	}

	// Send initial connection confirmation so the frontend knows we're live.
	fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ok\"}\n\n")
	flusher.Flush()

	// Track the last poll time so we only push new events.
	lastCheck := time.Now().UTC()
	// (#989 R69) throttled outage visibility, mirroring the #983 R67 fix on
	// the sibling event stream in http.go: a silent nil return kept the
	// stream "connected" while delivering nothing for the whole outage.
	var lastPollWarn time.Time

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case t := <-ticker.C:
			events, err := s.pollThreatEvents(r, tenantID, lastCheck)
			if err != nil {
				// (#989 R69) Throttled log keeps the outage observable without
				// flooding per tick. lastCheck is NOT advanced on failure, so
				// events produced during the outage are still delivered after
				// recovery (the old code advanced it unconditionally, opening a
				// permanent loss window).
				if time.Since(lastPollWarn) > time.Minute {
					slog.Warn("threat feed stream: event poll failed", "tenant_id", tenantID, "error", err)
					lastPollWarn = time.Now()
				}
				continue
			}
			for _, evt := range events {
				data, _ := json.Marshal(evt)
				fmt.Fprintf(w, "data: %s\n\n", data)
			}
			flusher.Flush()
			lastCheck = t.UTC()
		}
	}
}

// pollThreatEvents queries recent suspicious audit events since the last check.
// Returns SSE-formatted threat events derived from failed/denied audit events.
func (s *HTTPServer) pollThreatEvents(r *http.Request, tenantID uuid.UUID, since time.Time) ([]SSEThreatEvent, error) {
	if s.svc == nil || tenantID == uuid.Nil {
		return nil, nil
	}

	// Query failed/denied events from the audit trail as threat indicators.
	filter := domain.ListFilter{
		TenantID:   tenantID,
		StartTime:  &since,
		Descending: true,
	}

	auditEvents, _, err := s.svc.ListEvents(r.Context(), filter, 1, 20)
	if err != nil {
		// (#989 R69) propagate to the caller loop: it logs throttled and
		// keeps the stream alive instead of silently delivering nothing.
		return nil, err
	}
	if len(auditEvents) == 0 {
		return nil, nil
	}

	var events []SSEThreatEvent
	for _, e := range auditEvents {
		// Skip successful events — only surface failures and denials as threats.
		if e.Result == domain.ResultSuccess {
			continue
		}

		severity := "medium"
		if e.Result == "denied" || e.Action == "login" && e.Result == "failure" {
			severity = "high"
		}

		description := fmt.Sprintf("%s — %s by %s", e.Action, e.Result, e.ActorName)
		if e.IPAddress != "" {
			description += fmt.Sprintf(" from %s", stripCIDR(e.IPAddress))
		}

		events = append(events, SSEThreatEvent{
			ID:          e.ID.String(),
			Severity:    severity,
			Type:        e.Action,
			Description: description,
			SourceIP:    stripCIDR(e.IPAddress),
			Indicators:  []string{},
			Target:      e.ResourceName,
			Source:      "audit_engine",
			CreatedAt:   e.CreatedAt.Format(time.RFC3339),
		})
	}

	return events, nil
}
