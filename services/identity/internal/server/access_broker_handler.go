package server

import (
	"log/slog"

	"encoding/json"
	"fmt"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"net/http"
	"net/url"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handleZTNA routes ZTNA Access Broker endpoints.
func (h *HTTPHandler) handleZTNA(w http.ResponseWriter, r *http.Request) {
	// (#300 R123) ZTNA is the access-control surface itself: protected_apps
	// carry upstream_url/auth_mode/access_policy/inject_headers and the
	// CRUD family had neither an in-service gate nor a gateway prefix.
	// Write arms (POST/PUT/DELETE via ztnaCreateApp/ztnaAppByID) and the
	// whole config read surface are admin-only; inject_headers is an
	// auth-header forgery primitive the moment the gateway RegisterApp
	// sync lands (latent, #294 pattern).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/ztna/apps"):
		switch r.Method {
		case http.MethodGet:
			h.ztnaListApps(w, r)
		case http.MethodPost:
			h.ztnaCreateApp(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.HasSuffix(path, "/ztna/access-logs"):
		h.ztnaListLogs(w, r)
	case strings.HasSuffix(path, "/ztna/metrics"):
		h.ztnaMetrics(w, r)
	case strings.HasSuffix(path, "/ztna/test-policy"):
		h.ztnaTestPolicy(w, r)
	case strings.Contains(path, "/ztna/apps/"):
		h.ztnaAppByID(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func validateProtectedAppIngress(app *ProtectedApp) *string {
	// (#871 R69) the gateway consumer (protected_app_router.go RegisterApp)
	// url.Parse-fails an invalid upstream and SILENTLY drops the route - the
	// app would be created/updated yet unreachable. Reject at ingress.
	// Shared by the POST and PUT arms (sa-267: PUT initially bypassed).
	if u, err := url.Parse(app.UpstreamURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		msg := "upstream_url must be a valid http(s) URL"
		return &msg
	}
	// The JSONB blobs are stored as-is; cap their marshaled size so a 1MB
	// body cannot park an unbounded object in every read path.
	if b, err := json.Marshal(app.AccessPolicy); err != nil || len(b) > 64<<10 {
		msg := "access_policy too large or invalid"
		return &msg
	}
	if b, err := json.Marshal(app.InjectHeaders); err != nil || len(b) > 64<<10 {
		msg := "inject_headers too large or invalid"
		return &msg
	}
	return nil
}

func (h *HTTPHandler) ztnaCreateApp(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	var app ProtectedApp
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&app); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	app.TenantID = tc.TenantID
	if app.Name == "" || app.Slug == "" || app.UpstreamURL == "" {
		writeJSONError(w, http.StatusBadRequest, "name, slug, upstream_url required")
		return
	}
	if msg := validateProtectedAppIngress(&app); msg != nil {
		writeJSONError(w, http.StatusBadRequest, *msg)
		return
	}
	if err := validateProtectedAppCaps(&app); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if app.AuthMode == "" {
		app.AuthMode = "jwt"
	}
	if app.RateLimitPerMin == 0 {
		app.RateLimitPerMin = 100
	}
	app.Enabled = true
	if err := h.abRepo.CreateApp(r.Context(), &app); err != nil {
		slog.Error("ztna app create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to create app")
		return
	}
	writeJSON(w, http.StatusCreated, app)
}

func (h *HTTPHandler) ztnaListApps(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	apps, err := h.abRepo.ListApps(r.Context(), tc.TenantID)
	if err != nil {
		slog.Error("ztna apps list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed")
		return
	}
	if apps == nil {
		apps = []*ProtectedApp{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps, "total": len(apps)})
}

func (h *HTTPHandler) ztnaAppByID(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 5 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	appID, err := uuid.Parse(parts[len(parts)-1])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid app id")
		return
	}
	switch r.Method {
	case http.MethodPut:
		var app ProtectedApp
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&app); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		// (#396 R204) mirror the create arm's contract: the PUT used to
		// decode the whole ProtectedApp with zero checks, so a partial
		// body zero-overwrote upstream_url/auth_mode and flipped enabled
		// false, silently killing the route (GetAppBySlug filters
		// enabled=TRUE). Enabled stays decoded - explicit disable is a
		// legitimate update operation.
		if app.Name == "" || app.UpstreamURL == "" {
			writeJSONError(w, http.StatusBadRequest, "name, upstream_url required")
			return
		}
		if err := validateProtectedAppCaps(&app); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if msg := validateProtectedAppIngress(&app); msg != nil {
			// (#871 R69, sa-267) PUT arm initially bypassed the POST checks.
			writeJSONError(w, http.StatusBadRequest, *msg)
			return
		}
		if app.AuthMode == "" {
			app.AuthMode = "jwt"
		}
		if app.RateLimitPerMin == 0 {
			app.RateLimitPerMin = 100
		}
		app.ID = appID
		app.TenantID = tc.TenantID
		if err := h.abRepo.UpdateApp(r.Context(), &app); err != nil {
			slog.Error("ztna app update failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed")
			return
		}
		writeJSON(w, http.StatusOK, app)
	case http.MethodDelete:
		if err := h.abRepo.DeleteApp(r.Context(), appID, tc.TenantID); err != nil {
			// (#R199 V1, sa-172/sa-174) map not-found to 404 like
			// journeyDelete:334 - a benign missing-app DELETE must not be
			// reported as a server fault.
			if ge, ok := ggiderrors.AsGGIDError(err); ok && ge.Code == ggiderrors.ErrNotFound {
				writeJSONError(w, http.StatusNotFound, "not found")
				return
			}
			slog.Error("ztna app delete failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) ztnaListLogs(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	var appID *uuid.UUID
	if aid := r.URL.Query().Get("app_id"); aid != "" {
		id, err := uuid.Parse(aid)
		if err != nil {
			// (#871 R69) a silently ignored bad filter degrades to full-tenant
			// logs - the caller asked for one app and got everything.
			writeJSONError(w, http.StatusBadRequest, "invalid app_id")
			return
		}
		appID = &id
	}
	logs, err := h.abRepo.ListAccessLogs(r.Context(), tc.TenantID, appID, 50)
	if err != nil {
		slog.Error("ztna access logs list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed")
		return
	}
	if logs == nil {
		logs = []*AppAccessLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs, "total": len(logs)})
}

func (h *HTTPHandler) ztnaMetrics(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	apps, err := h.abRepo.ListApps(r.Context(), tc.TenantID)
	if err != nil {
		// (#465 R259) fabricated-success fix: metrics used to render
		// all-zero on DB failure.
		writeJSONError(w, http.StatusInternalServerError, "failed to list access broker apps")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total_apps":     len(apps),
		"enabled_apps":   len(apps),
		"health_summary": map[string]int{"healthy": 0, "unhealthy": 0, "unknown": len(apps)},
	})
}

func (h *HTTPHandler) ztnaTestPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		AccessPolicy map[string]any `json:"access_policy"`
		User         map[string]any `json:"user"`
		Security     map[string]any `json:"security"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	decision := evaluateAccessPolicy(req.AccessPolicy, req.User, req.Security)
	writeJSON(w, http.StatusOK, decision)
}

// PDPDecision is the result of an access policy evaluation.
type PDPDecision struct {
	Decision string `json:"decision"` // allow, deny, stepup
	Reason   string `json:"reason,omitempty"`
}

// evaluateAccessPolicy performs a simplified ABAC condition evaluation.
// Conditions are checked against user + security context maps.
func evaluateAccessPolicy(policy, user, security map[string]any) PDPDecision {
	if len(policy) == 0 {
		return PDPDecision{Decision: "allow", Reason: "no policy configured"}
	}
	conditions, ok := policy["conditions"].(map[string]any)
	if !ok {
		return PDPDecision{Decision: "allow", Reason: "no conditions in policy"}
	}
	// Check "and" conditions.
	andConds, ok := conditions["and"].([]any)
	if !ok {
		return PDPDecision{Decision: "allow", Reason: "no and-conditions"}
	}
	for _, cond := range andConds {
		condMap, ok := cond.(map[string]any)
		if !ok {
			continue
		}
		for key, expected := range condMap {
			actual := resolveAttribute(key, user, security)
			if !matchConditionValue(actual, expected) {
				return PDPDecision{Decision: "deny", Reason: "condition failed: " + key}
			}
		}
	}
	return PDPDecision{Decision: "allow"}
}

func resolveAttribute(key string, user, security map[string]any) any {
	if strings.HasPrefix(key, "$user.") {
		return user[strings.TrimPrefix(key, "$user.")]
	}
	if strings.HasPrefix(key, "$security.") {
		return security[strings.TrimPrefix(key, "$security.")]
	}
	return nil
}

func matchConditionValue(actual, expected any) bool {
	// Handle $eq, $in operators.
	if expMap, ok := expected.(map[string]any); ok {
		if eq, has := expMap["$eq"]; has {
			return anyEqual(actual, eq)
		}
		if in, has := expMap["$in"].([]any); has {
			for _, v := range in {
				if anyEqual(actual, v) {
					return true
				}
			}
			return false
		}
	}
	return anyEqual(actual, expected)
}

func anyEqual(a, b any) bool {
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// validateProtectedAppCaps enforces per-field length caps (#431 R223): all
// protected_apps columns are TEXT, so without caps a tenant admin can park
// ~1MB strings per row (list-endpoint read amplification + unbounded row
// growth). The 1MB body reader alone is not a field contract.
func validateProtectedAppCaps(app *ProtectedApp) error {
	if len(app.Name) > 128 {
		return fmt.Errorf("name exceeds 128 characters")
	}
	if len(app.Slug) > 128 {
		return fmt.Errorf("slug exceeds 128 characters")
	}
	if len(app.UpstreamURL) > 2048 {
		return fmt.Errorf("upstream_url exceeds 2048 characters")
	}
	if len(app.Icon) > 256<<10 {
		return fmt.Errorf("icon exceeds 256KB")
	}
	if len(app.Description) > 2000 {
		return fmt.Errorf("description exceeds 2000 characters")
	}
	if len(app.HealthCheckPath) > 512 {
		return fmt.Errorf("health_check_path exceeds 512 characters")
	}
	// (#438 R227) auth_mode is an enum-ish TEXT column that slipped the
	// #431 column-list sweep: uncapped it allowed ~1MB junk per row. The
	// codebase's only producer is the "jwt" default - whitelist the obvious
	// forward set and reject unknowns explicitly.
	switch app.AuthMode {
	case "jwt", "oidc", "api_key":
		// ok
	default:
		return fmt.Errorf("auth_mode must be one of: jwt, oidc, api_key")
	}
	return nil
}
