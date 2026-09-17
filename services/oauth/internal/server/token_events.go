package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// TokenEvent represents a token lifecycle event for the SSE stream.
type TokenEvent struct {
	Type      string    `json:"type"` // issued, refreshed, revoked, expired
	TokenID   string    `json:"token_id"`
	ClientID  string    `json:"client_id"`
	UserID    string    `json:"user_id"`
	Scope     string    `json:"scope"`
	Timestamp time.Time `json:"timestamp"`
}

var (
	tokenEventMu sync.Mutex
	tokenEvents  []TokenEvent
	tokenSubs    []chan TokenEvent
)

// EmitTokenEvent broadcasts a token lifecycle event to all SSE subscribers.
func EmitTokenEvent(evt TokenEvent) {
	tokenEventMu.Lock()
	defer tokenEventMu.Unlock()
	tokenEvents = append(tokenEvents, evt)
	if len(tokenEvents) > 10000 {
		tokenEvents = tokenEvents[len(tokenEvents)-5000:]
	}
	for _, ch := range tokenSubs {
		select {
		case ch <- evt:
		default: // drop if subscriber is slow
		}
	}
}

// GET /api/v1/oauth/token-events/stream (SSE)
func handleTokenEventStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	// SECURITY (#164 R66): token events carry token_id/client_id/user_id/
	// scope for ALL tenants - this stream used to be anonymously reachable
	// via the unanchored publicPaths prefix match on /api/v1/oauth/token.
	if !requireVerifiedAdmin(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "streaming not supported by this server"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Subscribe
	ch := make(chan TokenEvent, 100)
	tokenEventMu.Lock()
	tokenSubs = append(tokenSubs, ch)
	// Send recent history
	recent := tokenEvents
	if len(recent) > 50 {
		recent = recent[len(recent)-50:]
	}
	tokenEventMu.Unlock()
	defer func() {
		tokenEventMu.Lock()
		for i, s := range tokenSubs {
			if s == ch {
				tokenSubs = append(tokenSubs[:i], tokenSubs[i+1:]...)
				break
			}
		}
		tokenEventMu.Unlock()
		close(ch)
	}()

	// Send recent events first
	for _, evt := range recent {
		data, _ := json.Marshal(map[string]string{
			"type":      evt.Type,
			"token_id":  evt.TokenID,
			"client_id": evt.ClientID,
			"timestamp": evt.Timestamp.Format(time.RFC3339),
		})
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
	flusher.Flush()

	// Stream new events
	ctx := r.Context()
	// (#480(B) R271) heartbeat used time.After(30s) inside for-select:
	// every arriving token event discarded an un-fired 30s timer
	// (allocation/timer churn for the lifetime of the stream). A single
	// ticker is the correct shape.
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case evt := <-ch:
			data, _ := json.Marshal(map[string]string{
				"type":      evt.Type,
				"token_id":  evt.TokenID,
				"client_id": evt.ClientID,
				"user_id":   evt.UserID,
				"scope":     evt.Scope,
				"timestamp": evt.Timestamp.Format(time.RFC3339),
			})
			// (#810 R42) ignored write errors kept the handler spinning on a
			// dead connection (holding the tokenSubs slot) until the client
			// reconnected - with WriteTimeout no longer firing at 30s this
			// window had no bound at all. Exit on the first failed write.
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprintf(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
