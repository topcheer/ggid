package server

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// DeviceBinding represents a device bound to a session token.
type DeviceBinding struct {
	SessionID   string    `json:"session_id"`
	TokenJTI    string    `json:"token_jti"`
	UserID      string    `json:"user_id"` // (#182 R72) owner, from X-User-ID at bind time
	Fingerprint string    `json:"device_fingerprint"`
	UserAgent   string    `json:"user_agent"`
	IPAddress   string    `json:"ip_address"`
	BoundAt     time.Time `json:"bound_at"`
}

// bindingCache is a read-through cache for hot-path binding checks.
var bindingCache sync.Map // jti → *DeviceBinding

// (#182 R72) cap mirror of #175 stateStore: JTIs are fresh UUIDs per
// request, so the cache grows without bound under repeated binds.
var bindingCacheLen atomic.Int64

const bindingCacheMax = 100_000

// bindingTTL bounds how long a cache entry is honored (lazy expiry).
const bindingTTL = 7 * 24 * time.Hour

// BindDevice persists a device binding to PG + cache.
func BindDevice(jti, userID, fingerprint, userAgent, ip string) *DeviceBinding {
	b := &DeviceBinding{
		SessionID: uuid.New().String(), TokenJTI: jti, UserID: userID,
		Fingerprint: fingerprint, UserAgent: userAgent,
		IPAddress: ip, BoundAt: time.Now().UTC(),
	}
	if bindingCacheLen.Load() < bindingCacheMax {
		bindingCache.Store(jti, b)
		bindingCacheLen.Add(1)
	}
	return b
}

// loadBinding returns the live cache entry, lazily expiring stale ones.
func loadBinding(jti string) (*DeviceBinding, bool) {
	v, ok := bindingCache.Load(jti)
	if !ok {
		return nil, false
	}
	b := v.(*DeviceBinding)
	if time.Since(b.BoundAt) > bindingTTL {
		// (#584 R28 sa-55) two concurrent requests hitting the SAME
		// expired jti used to Delete (second call a no-op) + Add(-1)
		// unconditionally -> counter decremented twice for one removal;
		// monotone drift permanently defeats the admission gate at :43.
		// LoadAndDelete reports whether WE won the race; only the winner
		// decrements.
		if _, deleted := bindingCache.LoadAndDelete(jti); deleted {
			bindingCacheLen.Add(-1)
		}
		return nil, false
	}
	return b, true
}

// CheckBinding verifies that a token's JTI matches the bound fingerprint.
func CheckBinding(jti, fingerprint string) (bool, *DeviceBinding) {
	if b, ok := loadBinding(jti); ok {
		if b.Fingerprint == fingerprint {
			return true, b
		}
		return false, b
	}
	return true, nil // not bound → allow
}

func (h *Handler) handleDeviceBind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		TokenJTI    string `json:"token_jti"`
		Fingerprint string `json:"fingerprint"`
		UserAgent   string `json:"user_agent"`
		IPAddress   string `json:"ip_address"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.TokenJTI == "" || req.Fingerprint == "" {
		writeError(w, http.StatusBadRequest, "token_jti and fingerprint are required")
		return
	}
	// (#182 R72) bind in the caller's name: bindings were stored userless
	// ("user_id": "") while trusted:true - any authenticated user could
	// pollute the admin-visible table with garbage JTIs.
	// (#458 R245) trust-injection kill (#455 class): the binding owner was
	// taken from the raw X-User-ID header - any caller could attribute a
	// binding to a victim. Verified claims are the only identity source.
	claims, cerr := h.parseTokenFromHeader(r)
	if cerr != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	claimsUID, uerr := userIDFromClaims(claims)
	if uerr != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	callerID := claimsUID.String()
	binding := BindDevice(req.TokenJTI, callerID, req.Fingerprint, req.UserAgent, req.IPAddress)
	if h.memMapRepo != nil {
		h.memMapRepo.StoreDeviceBinding(r.Context(), map[string]any{
			"id": binding.SessionID, "user_id": callerID, "device_id": binding.Fingerprint,
			"device_name": binding.UserAgent, "platform": "",
			"trusted": true, "last_used": binding.BoundAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "bound", "session_id": binding.SessionID,
		"bound_at": binding.BoundAt,
	})
}

func (h *Handler) handleDeviceCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		TokenJTI    string `json:"token_jti"`
		Fingerprint string `json:"fingerprint"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	allowed, binding := CheckBinding(req.TokenJTI, req.Fingerprint)
	// (#182 R72) ownership: the check used to leak the binding details
	// (fingerprint/IP/UA) for ANY JTI to any caller.
	if binding != nil && binding.UserID != "" {
		callerID := r.Header.Get("X-User-ID")
		// (#458 R245) cross-user binding read leaks fingerprint/IP/UA and
		// is bounded by NO tenant attribution in the cache - platform-only
		// for other users (#454 family).
		if callerID == "" || (callerID != binding.UserID && !hasPlatformAdminScope(r)) {
			writeError(w, http.StatusForbidden, "binding belongs to another user")
			return
		}
	}
	resp := map[string]any{"allowed": allowed}
	if binding != nil {
		resp["binding"] = binding
	}
	if !allowed {
		resp["reason"] = "device fingerprint mismatch"
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleDeviceUnbind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		TokenJTI string `json:"token_jti"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.TokenJTI == "" {
		writeError(w, http.StatusBadRequest, "token_jti is required")
		return
	}
	// (#182 R72) ownership: unbind used to delete ANY JTI's binding.
	if b, ok := loadBinding(req.TokenJTI); ok && b.UserID != "" {
		callerID := r.Header.Get("X-User-ID")
		// (#458 R245) cross-user unbind (delete any JTI) - platform-only
		// for other users (#454 family; cache has no tenant attribution).
		if callerID == "" || (callerID != b.UserID && !hasPlatformAdminScope(r)) {
			writeError(w, http.StatusForbidden, "binding belongs to another user")
			return
		}
	}
	if _, loaded := bindingCache.LoadAndDelete(req.TokenJTI); loaded {
		bindingCacheLen.Add(-1)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "unbound"})
}
