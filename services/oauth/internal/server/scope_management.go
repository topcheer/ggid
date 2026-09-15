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
	// (R482 sa-50 F3) previously ANY authenticated caller could register
	// scopes (no admin gate); names with spaces/newlines pollute the
	// strings.Split(" ") scope semantic domain used by the authorize flow.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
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
		// (R482) name bounds + format: scope tokens are matched by exact
		// string and parsed from space-delimited authorize requests; keep
		// them to a conservative charset and length.
		if len(scope.Name) > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name allows at most 64 chars"})
			return
		}
		for _, ch := range scope.Name {
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == ':' || ch == '-' || ch == '.') {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name must match [a-z0-9_:.\\-]+"})
				return
			}
		}
		if len(scope.Description) > 512 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "description allows at most 512 chars"})
			return
		}
		// (R482 sa-52 C2) attributes carried no count/length caps (1MB body
		// cap + admin gate remain the outer bounds).
		if len(scope.Attributes) > 32 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "attributes allows at most 32 entries"})
			return
		}
		for _, a := range scope.Attributes {
			if len(a) == 0 || len(a) > 128 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "attribute entries must be 1-128 chars"})
				return
			}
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
