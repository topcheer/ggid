package server

import (
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"net/http"
	"sort"
	"time"
)

// GET /api/v1/auth/login-velocity?user_id=X&window=1h
func (h *Handler) handleLoginVelocity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	userID := r.URL.Query().Get("user_id")
	window := r.URL.Query().Get("window")
	if userID == "" {
		writeError(w, http.StatusBadRequest, "user_id required")
		return
	}
	// (#451 R239 sa-108) user-scoped security signal: the store is keyed by
	// the target's identifier with no tenant predicate, so the read is
	// owner-or-admin (any tenant member could otherwise enumerate another
	// user's login IPs - the same shape the avatar/timeline arms gate).
	if r.Header.Get("X-User-ID") != userID &&
		!hasAuthScope(r.Header.Get("X-Scopes"), "tenant:admin") &&
		!hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin") {
		writeError(w, http.StatusForbidden, "owner or admin scope required")
		return
	}
	windowDur := 3600
	if d, err := time.ParseDuration(window); err == nil && d > 0 && d <= 168*time.Hour { // (#168 R67) negative/oversized windows used to be accepted err-only: a negative window put the cutoff in the FUTURE, excluding every real attempt and silently zeroing the anomaly signal
		windowDur = int(d.Seconds())
	}

	// (#117 R49) SECURITY-INTEGRITY: this endpoint previously returned
	// hardcoded constants (login_count:3, velocity 72, is_anomalous:true,
	// invented IPs/locations) for ANY user - a fabricated security signal.
	// It now computes from the real login-attempt store (Redis sorted set
	// ggid:login_attempts:<key>, written by RecordLoginAttempt on every
	// login). The store is keyed by username; user_id is used as that key
	// (callers pass the login identifier).
	resp := map[string]any{
		"user_id":              userID,
		"window_seconds":       windowDur,
		"login_count":          0,
		"unique_ips":           []string{},
		"unique_devices":       0,
		"avg_interval_seconds": 0,
		"velocity_score":       0,
		"velocity_level":       "normal",
		"is_anomalous":         false,
		"baseline_avg":         0.0,
		"checked_at":           time.Now().UTC().Format(time.RFC3339),
	}
	if h.authSvc != nil {
		if attempts, err := h.authSvc.GetLoginAttempts(r.Context(), userID, 100); err == nil {
			// (#453 R240) same tenant predicate as the admin endpoint:
			// owner and tenant-admin reads are bounded to their tenant;
			// platform admins see all (incl legacy "" entries).
			if !hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin") {
				callerTenant := ""
				if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
					callerTenant = tc.TenantID.String()
				}
				filtered := attempts[:0]
				for _, a := range attempts {
					if a.TenantID != "" && a.TenantID == callerTenant {
						filtered = append(filtered, a)
					}
				}
				attempts = filtered
			}
			now := time.Now().UTC()
			cutoff := now.Add(-time.Duration(windowDur) * time.Second)
			ipSet := map[string]bool{}
			uaSet := map[string]bool{}
			var tsInWindow []time.Time
			for _, a := range attempts {
				ts := a.Timestamp.UTC()
				if ts.Before(cutoff) || ts.After(now) {
					continue
				}
				tsInWindow = append(tsInWindow, ts)
				if a.IPAddress != "" {
					ipSet[a.IPAddress] = true
				}
				if a.UserAgent != "" {
					uaSet[a.UserAgent] = true
				}
			}
			ips := make([]string, 0, len(ipSet))
			for ip := range ipSet {
				ips = append(ips, ip)
			}
			sort.Strings(ips)
			resp["login_count"] = len(tsInWindow)
			resp["unique_ips"] = ips
			resp["unique_devices"] = len(uaSet)
			if len(tsInWindow) >= 2 {
				sort.Slice(tsInWindow, func(i, j int) bool { return tsInWindow[i].Before(tsInWindow[j]) })
				total := tsInWindow[len(tsInWindow)-1].Sub(tsInWindow[0]).Seconds()
				resp["avg_interval_seconds"] = int(total / float64(len(tsInWindow)-1))
			}
			// Simple velocity heuristic: burst count + IP spread.
			score := len(tsInWindow)*10 + (len(ipSet)-1)*15
			if score > 100 {
				score = 100
			}
			if len(tsInWindow) > 0 {
				resp["baseline_avg"] = float64(len(tsInWindow)) / (float64(windowDur) / 3600.0)
			}
			resp["velocity_score"] = score
			level := "normal"
			switch {
			case score >= 70:
				level = "critical"
			case score >= 50:
				level = "elevated"
			case score >= 30:
				level = "moderate"
			}
			resp["velocity_level"] = level
			resp["is_anomalous"] = score >= 70
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
