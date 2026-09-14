package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// versionCache provides test/dev fallback when no DB is available.
var versionCache sync.Map // clientID → []ClientVersion

// (#625 R43) version numbering is count-then-insert (no DB unique
// constraint on the uuid key) and the cache append is load->append->store:
// two concurrent POSTs for one client produced duplicate version numbers
// and lost cache updates. One mutex serializes the whole allocate+persist
// window per process.
var clientVersionMu sync.Mutex

type ClientVersion struct {
	Version   int            `json:"version"`
	Config    map[string]any `json:"config"`
	CreatedAt time.Time      `json:"created_at"`
	Note      string         `json:"note,omitempty"`
}

// POST /api/v1/oauth/clients/{id}/version
// GET /api/v1/oauth/clients/{id}/versions
func handleClientVersioning(w http.ResponseWriter, r *http.Request) {
	clientID := strings.TrimPrefix(r.URL.Path, "/api/v1/oauth/clients/")
	if strings.HasSuffix(clientID, "/versions") {
		clientID = strings.TrimSuffix(clientID, "/versions")
	} else if strings.HasSuffix(clientID, "/version") {
		clientID = strings.TrimSuffix(clientID, "/version")
	}
	if clientID == "" || strings.Contains(clientID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid client_id"})
		return
	}
	// (#646 R50) twin of the #639 rate-limits canon: uuid shape check on
	// the path id (was only non-empty, no slash).
	if _, uerr := uuid.Parse(clientID); uerr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_id must be a UUID"})
		return
	}
	// (#646 R50) POST /version is a persistent mutation (Store to
	// oauth_client_versions + versionCache append) but carried no admin
	// gate while the rate-limits twin got one in #639 - the #643-style
	// sibling miss. Owning-tenant auth alone must not push config blobs.
	if r.Method == http.MethodPost && !hasAdminScopeHeader(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin scope required"})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/versions") && r.Method == http.MethodGet {
		var versions []map[string]any
		if mapRepoVar != nil {
			// (#644 R49) materialize-one via WHERE pushdown (#632 canon):
			// List() pulled EVERY client's version rows then filtered in Go.
			rows, _ := mapRepoVar.ListByKey(r.Context(), "oauth_client_versions", "client_id", clientID, 200)
			versions = rows
		}
		if versions == nil {
			// Cache fallback for tests without DB.
			if v, ok := versionCache.Load(clientID); ok {
				versions = v.([]map[string]any)
			}
		}
		if versions == nil {
			versions = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "versions": versions, "total": len(versions)})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/version") && r.Method == http.MethodPost {
		var req struct {
			Config map[string]any `json:"config"`
			Note   string         `json:"note"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}

		versionNum := 1
		clientVersionMu.Lock()
		defer clientVersionMu.Unlock()
		if mapRepoVar != nil {
			// (#474(B) R271) the List error was swallowed: on outage
			// count=0 silently RESET version numbering to 1 - the Save
			// below then collides/overwrites existing v1..vN. Fail
			// honest instead of fabricating a numbering reset.
			rows, lerr := mapRepoVar.ListByKey(r.Context(), "oauth_client_versions", "client_id", clientID, 1)
			if lerr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "version store unavailable"})
				return
			}
			// (#644 R49) count via pushdown: any row proves >=1; the exact
			// count is only needed for the next version number, so fetch the
			// newest row's version and increment - same result, no full scan.
			versionNum = 1
			if len(rows) > 0 {
				if v, ok := rows[0]["version"].(float64); ok {
					versionNum = int(v) + 1
				} else {
					versionNum = len(rows) + 1
				}
			}
		}
		ver := ClientVersion{Version: versionNum, Config: req.Config, CreatedAt: time.Now().UTC(), Note: req.Note}
		if mapRepoVar != nil {
			verID := uuid.New().String()
			b, _ := json.Marshal(ver)
			var dataMap map[string]any
			json.Unmarshal(b, &dataMap)
			dataMap["client_id"] = clientID
			mapRepoVar.Store(r.Context(), "oauth_client_versions", verID, dataMap)
		}
		// Cache fallback.
		var existing []map[string]any
		if v, ok := versionCache.Load(clientID); ok {
			existing = v.([]map[string]any)
		}
		existing = append(existing, map[string]any{"version": ver.Version, "config": ver.Config, "note": ver.Note, "client_id": clientID})
		versionCache.Store(clientID, existing)
		writeJSON(w, http.StatusCreated, map[string]any{"status": "versioned", "client_id": clientID, "version": ver})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
}
