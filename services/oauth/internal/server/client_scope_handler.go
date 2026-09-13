package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

// POST /api/v1/oauth/clients/{id}/scopes — bind scopes to client
// DELETE /api/v1/oauth/clients/{id}/scopes/{scope} — unbind scope
func handleClientScopes(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/clients/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "client_id is required"})
		return
	}
	clientID := parts[0]
	if clientID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "client_id is required"})
		return
	}
	if parts[1] != "scopes" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid path"})
		return
	}

	switch r.Method {
	case http.MethodPost:
		var req struct {
			Scopes []string `json:"scopes"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		// (#515 R300) mirror CreateClient/UpdateClientMetadata
		// (oauth_service.go:227/:393): this binding path used to persist
		// caller-supplied scopes verbatim, so a tenant admin could grant a
		// client admin/platform:*/tenant:* scopes that the create/update
		// paths strip. (#515 R44 note) the tenant-vs-clientID comparison
		// leg noted open below is now SUBSTANTIALLY covered upstream: the
		// #226 R90 chokepoint (server.go GetClientForAuth ownership gate)
		// 404s any cross-tenant client_id before this handler runs. The
		// mapRepo real-store wiring remains the #53 fabricated-store item.
		safe := service.FilterSafeScopes(req.Scopes)
		data := map[string]any{
			"client_id": clientID, "scopes": safe, "updated_at": time.Now().UTC(),
		}
		if mapRepoVar != nil {
			// (#623 R42) error was discarded and 200 "bound" returned
			// unconditionally - fabricated success (family: #616).
			if err := mapRepoVar.Store(r.Context(), "oauth_client_scopes", clientID, data); err != nil {
				writeJSONError(w, r, http.StatusInternalServerError, "failed to persist client scopes")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "bound", "client_id": clientID, "scopes": safe})

	case http.MethodGet:
		var scopes []string
		if mapRepoVar != nil {
			if row, _ := mapRepoVar.Get(r.Context(), "oauth_client_scopes", clientID); row != nil {
				if s, ok := row["scopes"].([]any); ok {
					for _, v := range s {
						scopes = append(scopes, fmt.Sprintf("%v", v))
					}
				}
			}
		}
		if scopes == nil {
			scopes = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "scopes": scopes, "count": len(scopes)})

	case http.MethodDelete:
		if len(parts) >= 3 {
			// Delete specific scope from client. (#515 R300) this used to be
			// a stubbed 200 {"status":"removed"} without touching the store
			// - the GET right after disagreed. Real remove now.
			scopeName := parts[2]
			if mapRepoVar == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "scope store unavailable"})
				return
			}
			row, gerr := mapRepoVar.Get(r.Context(), "oauth_client_scopes", clientID)
			if gerr != nil || row == nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "no scopes bound for client"})
				return
			}
			var kept []string
			switch sv := row["scopes"].(type) {
			case []any:
				for _, v := range sv {
					kept = append(kept, fmt.Sprintf("%v", v))
				}
			case []string:
				for _, v := range sv {
					if v != scopeName {
						kept = append(kept, v)
					}
				}
			default:
				writeJSON(w, http.StatusConflict, map[string]any{"error": "stored scope binding malformed"})
				return
			}
			if len(kept) == 0 {
				mapRepoVar.Delete(r.Context(), "oauth_client_scopes", clientID)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			row["scopes"] = kept
			row["updated_at"] = time.Now().UTC()
			if err := mapRepoVar.Store(r.Context(), "oauth_client_scopes", clientID, row); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to persist scope removal"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "removed", "client_id": clientID, "scope": scopeName, "remaining": kept})
		} else {
			// Delete all scopes for client
			if mapRepoVar != nil {
				mapRepoVar.Delete(r.Context(), "oauth_client_scopes", clientID)
			}
			w.WriteHeader(http.StatusNoContent)
		}

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}
