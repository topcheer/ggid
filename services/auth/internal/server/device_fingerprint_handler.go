package server

import (
	"encoding/json"
	"fmt"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type DeviceFingerprint struct {
	ID           string    `json:"id"`
	UserID       string    `json:"user_id"`
	UserAgent    string    `json:"user_agent"`
	Screen       string    `json:"screen"`
	Timezone     string    `json:"timezone"`
	PluginsHash  string    `json:"plugins_hash"`
	FirstSeen    time.Time `json:"first_seen"`
	LastSeen     time.Time `json:"last_seen"`
	SessionCount int       `json:"session_count"`
}

var (
	deviceFPRegistryMu sync.RWMutex
	deviceFPRegistry   = make(map[string]*DeviceFingerprint)
)

// deviceFPCaller resolves the authenticated caller (#240 R96): the
// gateway-set X-User-ID (JWT-derived, stripped from clients), falling back
// to the JWT sub. Fail-closed: without an authenticated identity the
// register/list endpoints refuse rather than trusting body/query user_id.
// isBoundedDeviceFPAdmin (#566 F1 R322) reports whether the caller is a
// tenant:admin querying ANOTHER user without platform:admin - the #454
// R242 bounded mode. Legacy in-memory entries carry no tenant attribution,
// so bounded queries must not serve them.
func (h *Handler) isBoundedDeviceFPAdmin(r *http.Request, targetUserID string) bool {
	callerID, _ := h.deviceFPCaller(r)
	return targetUserID != callerID &&
		hasAuthScope(r.Header.Get("X-Scopes"), "tenant:admin") &&
		!hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin")
}

func (h *Handler) deviceFPCaller(r *http.Request) (string, bool) {
	if uid := r.Header.Get("X-User-ID"); uid != "" {
		return uid, true
	}
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	if tokenStr == "" || tokenStr == authHeader {
		return "", false
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	}); err != nil {
		return "", false
	}
	sub, _ := claims["sub"].(string)
	return sub, sub != ""
}

// deviceFPTarget returns the user_id the request may act on: the caller's
// own, unless the caller carries an admin scope AND names another user.
func (h *Handler) deviceFPTarget(r *http.Request, requested string) (string, bool) {
	caller, ok := h.deviceFPCaller(r)
	if !ok {
		return "", false
	}
	if requested != "" && requested != caller {
		if !hasAdminScope(r) {
			return "", false
		}
		return requested, true
	}
	return caller, true
}

// POST /api/v1/auth/devices/register — register device fingerprint
// GET /api/v1/auth/devices/list?user_id=X — list user's devices
func (h *Handler) handleDeviceFingerprint(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			UserID      string `json:"user_id"`
			UserAgent   string `json:"user_agent"`
			Screen      string `json:"screen"`
			Timezone    string `json:"timezone"`
			PluginsHash string `json:"plugins_hash"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#240 R96) bind the registration to the authenticated caller;
		// body user_id may only name another user for admins.
		userID, ok := h.deviceFPTarget(r, req.UserID)
		if !ok {
			writeError(w, http.StatusForbidden, "cannot register devices for another user")
			return
		}
		// (#240 R96) cap attacker-influenced fields so the registry key and
		// the stored row stay bounded.
		for _, f := range []string{req.UserAgent, req.Screen, req.Timezone, req.PluginsHash} {
			if len(f) > 512 {
				writeError(w, http.StatusBadRequest, "field too long")
				return
			}
		}

		// Check if this fingerprint already exists (same user + same hash)
		fpKey := userID + ":" + req.PluginsHash + ":" + req.UserAgent
		now := time.Now().UTC()

		// (#249 R99) per-user device cap: fpKey includes attacker-rotatable
		// pluginsHash/UserAgent, so key dedup alone allowed unlimited rows
		// per user. Evict the stalest beyond 20.
		deviceFPRegistryMu.Lock()
		if count := countUserFP(userID); count >= 20 {
			evictOldestFP(userID)
		}
		deviceFPRegistryMu.Unlock()

		// Try PG first for existing fingerprint
		if h.memMapRepo != nil {
			if row, _ := h.memMapRepo.GetJSON(r.Context(), "auth_device_fingerprints_json", fpKey); row != nil {
				sessionCount, _ := row["session_count"].(float64)
				sessionCount++
				row["last_seen"] = now
				row["session_count"] = sessionCount
				h.memMapRepo.StoreJSON(r.Context(), "auth_device_fingerprints_json", fpKey, row)
				// (#251 R100) enforce the per-user cap in the DURABLE store -
				// the map-only cap never bounded this table.
				_ = h.memMapRepo.EnforceDeviceFPCap(r.Context(), userID, 20)
				row["last_seen"] = now
				writeJSON(w, http.StatusOK, map[string]any{"status": "existing", "device": row})
				return
			}
		}
		deviceFPRegistryMu.Lock()
		if fp, ok := deviceFPRegistry[fpKey]; ok {
			fp.LastSeen = now
			fp.SessionCount++
			deviceFPRegistryMu.Unlock()
			// PG write-through
			if h.memMapRepo != nil {
				h.memMapRepo.StoreJSON(r.Context(), "auth_device_fingerprints_json", fpKey, map[string]any{
					"id": fp.ID, "user_id": fp.UserID, "user_agent": fp.UserAgent,
					"screen": fp.Screen, "timezone": fp.Timezone, "plugins_hash": fp.PluginsHash,
					"first_seen": fp.FirstSeen, "last_seen": fp.LastSeen, "session_count": fp.SessionCount,
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status": "existing", "device": fp,
			})
			return
		}
		fp := &DeviceFingerprint{
			ID: uuid.New().String(), UserID: userID, UserAgent: req.UserAgent,
			Screen: req.Screen, Timezone: req.Timezone, PluginsHash: req.PluginsHash,
			FirstSeen: now, LastSeen: now, SessionCount: 1,
		}
		deviceFPRegistry[fpKey] = fp
		deviceFPRegistryMu.Unlock()
		// PG write-through
		if h.memMapRepo != nil {
			h.memMapRepo.StoreJSON(r.Context(), "auth_device_fingerprints_json", fpKey, map[string]any{
				"id": fp.ID, "user_id": fp.UserID, "user_agent": fp.UserAgent,
				"screen": fp.Screen, "timezone": fp.Timezone, "plugins_hash": fp.PluginsHash,
				"first_seen": fp.FirstSeen, "last_seen": fp.LastSeen, "session_count": fp.SessionCount,
			})
			// (#251 R100) same durable cap on the insert path.
			_ = h.memMapRepo.EnforceDeviceFPCap(r.Context(), userID, 20)
		}

		writeJSON(w, http.StatusCreated, map[string]any{
			"status": "registered", "device": fp,
		})
		return
	}

	if r.Method == http.MethodGet {
		// (#240 R96) ownership: query user_id may only name the caller
		// (admins may query others); identity fails closed.
		userID, ok := h.deviceFPTarget(r, r.URL.Query().Get("user_id"))
		if !ok {
			writeError(w, http.StatusForbidden, "cannot list devices for another user")
			return
		}

		// Try PG first, fall back to in-memory map
		if h.memMapRepo != nil {
			// (#459 R249) user-keyed bounded read (was: full-table scan with
			// Go-side user match); the tenant-bounded filter below still
			// applies per-row (#454 R242 semantics unchanged).
			rows, _ := h.memMapRepo.ListJSONByUser(r.Context(), "auth_device_fingerprints_json", userID, 1000)
			if len(rows) > 0 {
				// (#454 R242) an admin querying another user is bounded to
				// their own tenant (#453 pattern): the target's rows must
				// carry a matching tenant_id; legacy/unattributed rows are
				// platform-admin-only. Self-reads are unaffected.
				callerID, _ := h.deviceFPCaller(r)
				otherUser := userID != callerID
				bounded := otherUser && hasAuthScope(r.Header.Get("X-Scopes"), "tenant:admin") &&
					!hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin")
				callerTenant := ""
				if bounded {
					if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
						callerTenant = tc.TenantID.String()
					}
				}
				var devices []map[string]any
				for _, row := range rows {
					if uid, _ := row["user_id"].(string); uid != userID {
						continue
					}
					if bounded {
						rowTenant, _ := row["tenant_id"].(string)
						if rowTenant == "" || rowTenant != callerTenant {
							continue
						}
					}
					devices = append(devices, row)
				}
				writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "devices": devices, "device_count": len(devices)})
				return
			}
		}

		deviceFPRegistryMu.RLock()
		var devices []*DeviceFingerprint
		// (#566 F1 R322) same #454 R242 semantics as the PG arm above: an
		// admin querying ANOTHER user without platform:admin is bounded to
		// their own tenant - and legacy in-memory entries carry no tenant
		// attribution (struct has no TenantID), so NONE of them can prove
		// membership. The fallback used to filter only fp.UserID, leaking
		// cross-tenant device lists in the memMapRepo-nil / PG-miss mode.
		// Skip every row for bounded queries (legacy = platform-admin-only,
		// mirroring the PG arm's unattributed-row rule).
		bounded := h.isBoundedDeviceFPAdmin(r, userID)
		for _, fp := range deviceFPRegistry {
			if fp.UserID == userID && !bounded {
				devices = append(devices, fp)
			}
		}
		deviceFPRegistryMu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":      userID,
			"devices":      devices,
			"device_count": len(devices),
		})
		return
	}

	_ = strings.TrimSpace
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

// countUserFP counts the caller's registered devices. Caller holds
// deviceFPRegistryMu.
func countUserFP(userID string) int {
	n := 0
	for _, fp := range deviceFPRegistry {
		if fp.UserID == userID {
			n++
		}
	}
	return n
}

// evictOldestFP removes the least-recently-seen device of the user. Caller
// holds deviceFPRegistryMu.
func evictOldestFP(userID string) {
	var oldestKey string
	var oldest time.Time
	for k, fp := range deviceFPRegistry {
		if fp.UserID != userID {
			continue
		}
		if oldestKey == "" || fp.LastSeen.Before(oldest) {
			oldestKey, oldest = k, fp.LastSeen
		}
	}
	if oldestKey != "" {
		delete(deviceFPRegistry, oldestKey)
	}
}
