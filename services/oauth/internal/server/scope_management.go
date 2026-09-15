package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// CustomScope represents a user-defined OAuth/OIDC scope.
type CustomScope struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Attributes  []string  `json:"attributes,omitempty"`
	Required    bool      `json:"required"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// scopeCache is a read-through cache for scope lookups (hot path during token issuance).
var scopeCache sync.Map // name → *CustomScope

// scopeStoreAdapter is used by the scope management handlers for PG-backed operations.
// Set via SetScopeAdapter during server initialization.

func handleScopes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var scope CustomScope
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&scope); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
			return
		}
		if scope.Name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name is required"})
			return
		}
		// (#625 R43) no uniqueness check existed: re-POSTing an existing
		// scope silently overwrote its description/required/attributes
		// (last-writer-wins) while answering 201 created.
		if _, loaded := scopeCache.LoadOrStore(scope.Name, &scope); loaded {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "scope already exists", "scope": scope.Name})
			return
		}
		scope.ID = uuid.New().String()
		now := time.Now().UTC()
		scope.CreatedAt = now
		scope.UpdatedAt = now
		if mapRepoVar != nil {
			if err := mapRepoVar.Store(r.Context(), "oauth_custom_scopes", scope.Name, map[string]any{
				"id": scope.ID, "name": scope.Name, "description": scope.Description,
				"attributes": scope.Attributes, "required": scope.Required,
			}); err != nil {
				// (#627 R44) Store error was discarded and 201 returned
				// unconditionally - fabricated success (#623b/#625 family,
				// missed sibling in the same file).
				scopeCache.Delete(scope.Name) // undo the LoadOrStore registration
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to persist scope"})
				return
			}
		}
		writeJSON(w, http.StatusCreated, scope) // (#625 R43) cached by LoadOrStore above
	case http.MethodGet:
		var scopes []*CustomScope
		if mapRepoVar != nil {
			// (#721 R76) bounded scan on the append-only scopes table.
			rows, lerr := mapRepoVar.List(r.Context(), "oauth_custom_scopes", 500)
			if lerr != nil {
				// (#627 R44) DB fault fabricated {"scopes":[],"count":0} (#622 family).
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to load scopes"})
				return
			}
			for _, row := range rows {
				s := &CustomScope{
					ID: omGetString(row, "id"), Name: omGetString(row, "name"),
					Description: omGetString(row, "description"),
				}
				scopes = append(scopes, s)
			}
		}
		if scopes == nil {
			scopes = []*CustomScope{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"scopes": scopes, "count": len(scopes)})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

// --- helpers ---

func omGetString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}
