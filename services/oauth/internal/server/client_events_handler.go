package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// clientEvent represents a lifecycle event for an OAuth client.
type clientEvent struct {
	ID        string `json:"id"`
	ClientID  string `json:"client_id"`
	EventType string `json:"event_type"` // created, updated, rotated, suspended, reinstated
	ActorID   string `json:"actor_id"`
	Detail    string `json:"detail"`
	Timestamp string `json:"timestamp"`
}

// (#940 R52) recordClientEvent removed: zero callers repo-wide - the live
// writer is the POST /clients/{id}/events leg below (inline, r.Context()).

// GET /api/v1/oauth/clients/{id}/events — list lifecycle events for a client
// POST /api/v1/oauth/clients/{id}/events — record a manual event
func handleClientEvents(w http.ResponseWriter, r *http.Request) {
	// Extract client ID from path /api/v1/oauth/clients/{id}/events
	clientID := strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/clients/")
	clientID = strings.TrimSuffix(clientID, "/events")
	clientID = strings.TrimSuffix(clientID, "/")
	// (#176 R70) reject garbage clientIDs: the old flat /client-events route
	// reached this handler with the full literal path as clientID.
	if clientID == "" || strings.Contains(clientID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_id is required"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		var events []map[string]any
		if mapRepoVar != nil {
			// (#176 R70) filtered + bounded query (SQL WHERE + LIMIT 200) instead
			// of an unbounded full-table List with app-side filtering.
			events, _ = mapRepoVar.ListByKey(r.Context(), "oauth_client_events", "client_id", clientID, 200)
		}
		if events == nil {
			events = []map[string]any{}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"client_id": clientID,
			"events":    events,
			"total":     len(events),
			"event_type_summary": func() map[string]int {
				summary := map[string]int{}
				for _, e := range events {
					if et, ok := e["event_type"].(string); ok {
						summary[et]++
					}
				}
				return summary
			}(),
		})

	case http.MethodPost:
		var req struct {
			EventType string `json:"event_type"`
			ActorID   string `json:"actor_id"`
			Detail    string `json:"detail"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}

		validTypes := map[string]bool{
			"created": true, "updated": true, "rotated": true,
			"suspended": true, "reinstated": true,
		}
		if !validTypes[req.EventType] {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "event_type must be one of: created, updated, rotated, suspended, reinstated",
			})
			return
		}

		if req.ActorID == "" {
			req.ActorID = "system"
		}

		evt := clientEvent{
			ID:        uuid.New().String(),
			ClientID:  clientID,
			EventType: req.EventType,
			ActorID:   req.ActorID,
			Detail:    req.Detail,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
		if mapRepoVar != nil {
			// (#176 R70) direct map construction — was marshal->Unmarshal round-trip.
			mapRepoVar.Store(r.Context(), "oauth_client_events", evt.ID, map[string]any{
				"id": evt.ID, "client_id": clientID, "event_type": req.EventType,
				"actor_id": req.ActorID, "detail": req.Detail, "timestamp": evt.Timestamp,
			})
		}

		writeJSON(w, http.StatusCreated, evt)

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}
