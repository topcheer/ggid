package server

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

// requireVerifiedAdmin reports whether the request carries a gateway-
// verified PLATFORM admin identity (#190 R75). The gateway DELs client-
// supplied X-Is-Admin/X-Scopes and re-sets them from the verified JWT, so on
// the gateway path these headers are authoritative. The old X-Is-Admin
// fast path accepted tenant:admin too (the gateway sets X-Is-Admin:true for
// BOTH platform:admin and tenant:admin) - a tenant administrator could then
// rotate PLATFORM signing keys and read the all-tenant token event stream.
// Only an exact platform:admin scope grants access here.
func requireVerifiedAdmin(r *http.Request) bool {
	for _, s := range strings.Split(r.Header.Get("X-Scopes"), ",") {
		if strings.TrimSpace(s) == "platform:admin" {
			return true
		}
	}
	return false
}

// handleJWKSRotateWithKP handles POST /api/v1/oauth/jwks/rotate.
func handleJWKSRotateWithKP(w http.ResponseWriter, r *http.Request, kp *service.RotatingKeyProvider) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	// SECURITY (#164 R66): this endpoint used to be reachable WITHOUT auth
	// via the unanchored publicPaths prefix match - anonymous forced rotation
	// churned the active kid platform-wide and destabilized every cached-kid
	// validator.
	if !requireVerifiedAdmin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin scope required"})
		return
	}

	if kp == nil {
		writeJSON(w, http.StatusOK, map[string]any{"keys": []any{}, "rotation_enabled": false})
		return
	}

	oldKID := kp.KeyID()
	if err := kp.RotateKey(); err != nil {
		slog.Error("jwks rotation error", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal server error"})
		return
	}
	newKID := kp.KeyID()
	prevKID := kp.PreviousKeyID()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "rotated",
		"active_kid":   newKID,
		"previous_kid": prevKID,
		"old_kid":      oldKID,
		"rotated_at":   time.Now().UTC().Format(time.RFC3339),
		"grace_period": "24h",
	})
}

// handleJWKSRotationStatusWithKP handles GET /api/v1/oauth/jwks/rotation-status.
func handleJWKSRotationStatusWithKP(w http.ResponseWriter, r *http.Request, kp *service.RotatingKeyProvider) {
	// (#864 R65) rotation telemetry (active/previous kid + grace window)
	// follows the same key-rotation-is-platform-level policy as the rotate
	// sibling: requireVerifiedAdmin + the gateway platformOnlyPaths entry.
	// The grace window is a replay-reconnaissance signal for stale-key
	// tokens, so it is not for any authenticated caller.
	if !requireVerifiedAdmin(r) {
		writeJSONError(w, r, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	if kp == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false})
		return
	}

	activeKID := kp.KeyID()
	prevKID := kp.PreviousKeyID()
	graceExpired := kp.IsGracePeriodExpired()

	resp := map[string]any{
		"configured":           true,
		"active_kid":           activeKID,
		"has_previous_key":     prevKID != "",
		"grace_period_expired": graceExpired,
	}
	if prevKID != "" {
		resp["previous_kid"] = prevKID
	}

	writeJSON(w, http.StatusOK, resp)
}
