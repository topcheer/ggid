package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/pii"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// LifecycleEvent is an HR event from provision webhook → NATS.
type LifecycleEvent struct {
	TenantID  uuid.UUID      `json:"tenant_id"`
	EventType string         `json:"event_type"` // user.created, user.deleted, user.role_changed
	UserID    uuid.UUID      `json:"user_id"`
	UserAttrs map[string]any `json:"user_attrs"` // department, title, source_idp, etc.
}

// eventToTrigger maps HR event types to JML triggers.
func eventToTrigger(eventType string) string {
	switch eventType {
	case "user.created":
		return "joiner"
	case "user.role_changed":
		return "mover"
	case "user.deactivated", "user.deleted":
		return "leaver"
	case "user.reactivated":
		return "rejoiner"
	default:
		return ""
	}
}

// JMLEngine evaluates lifecycle events against rules and executes actions.
type JMLEngine struct {
	repo      *lifecycleRepo
	policyURL string   // policy service base URL for role assign/revoke
	natsConn  natsConn // NATS connection for session revoke + notifications
}

// natsConn is a minimal interface for NATS publish (avoids hard dependency).
type natsConn interface {
	Publish(subject string, data []byte) error
}

// jmlHTTPClient is the shared HTTP client for JML outbound calls (policy service,
// webhooks). The 10s timeout prevents goroutine leaks when downstream services
// are slow or unresponsive. Uses SSRF-safe dial to block private/loopback IPs.
var jmlHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		DialContext: ssrfSafeDialContext,
	},
}

// ssrfSafeDialContext blocks connections to private/loopback/link-local IPs.
func ssrfSafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, err
	}
	testMode := os.Getenv("GGID_ENV") == "test" || os.Getenv("GGID_DEV_MODE") == "true"
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			if testMode && ip.IsLoopback() {
				continue
			}
			return nil, fmt.Errorf("SSRF blocked: %s resolves to private IP %s", host, ip)
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

func newJMLEngine(repo *lifecycleRepo) *JMLEngine {
	return &JMLEngine{repo: repo}
}

// SetPolicyURL configures the policy service endpoint for role operations.
func (e *JMLEngine) SetPolicyURL(url string) {
	e.policyURL = url
}

// SetNATSConn injects the NATS connection for CAE events.
func (e *JMLEngine) SetNATSConn(nc natsConn) {
	e.natsConn = nc
}

// ProcessEvent evaluates a lifecycle event, matches rules, and executes actions.
func (e *JMLEngine) ProcessEvent(ctx context.Context, event LifecycleEvent) {
	trigger := eventToTrigger(event.EventType)
	if trigger == "" {
		return
	}

	rules, err := e.repo.FindMatchingRules(ctx, event.TenantID, trigger, event.UserAttrs)
	if err != nil {
		slog.Error("JML: failed to find matching rules", "error", err)
		return
	}

	for _, rule := range rules {
		for _, action := range rule.Actions {
			result := e.executeAction(action, event, rule)
			e.repo.LogExecution(ctx, &LifecycleExecution{
				TenantID:     event.TenantID,
				RuleID:       rule.ID,
				UserID:       event.UserID,
				Trigger:      trigger,
				ActionType:   action.Type,
				ActionParams: action.Params,
				Result:       result,
			})
		}
	}
}

func (e *JMLEngine) executeAction(action LifecycleAction, event LifecycleEvent, rule *LifecycleRule) string {
	switch action.Type {
	case "assign_role":
		roleIDStr, _ := action.Params["role_id"].(string)
		if roleIDStr == "" {
			return "failed: missing role_id param"
		}
		// Call policy service AssignRole via internal API.
		if err := e.callPolicyAssignRole(event.TenantID, event.UserID, roleIDStr); err != nil {
			slog.Error("JML: assign_role failed", "user_id", event.UserID, "error", err)
			return "failed: " + err.Error()
		}
		slog.Info("JML: assign_role success", "user_id", event.UserID, "role", roleIDStr)
		return "success"

	case "revoke_access":
		// (#293 R119) the policy-revoke failure was swallowed here
		// ("continue to CAE anyway") and the phase still reported
		// success - the user's roles SURVIVED while the run read
		// completed, invisible to the #285 anyFailed scan one layer
		// up. CAE revoke still runs best-effort, but the failure now
		// propagates so the run becomes completed_with_errors.
		revokeErr := e.callPolicyRevokeAll(event.TenantID, event.UserID)
		if revokeErr != nil {
			slog.Error("JML: revoke_access policy revoke failed", "user_id", event.UserID, "error", revokeErr)
		}
		if e.natsConn != nil {
			payload, _ := json.Marshal(map[string]any{
				"tenant_id": event.TenantID.String(),
				"user_id":   event.UserID.String(),
				"reason":    "lifecycle_leaver_" + rule.Name,
			})
			if err := e.natsConn.Publish("ggid.session.revoke", payload); err != nil {
				slog.Error("JML: CAE session revoke publish failed", "error", err)
				return "failed: CAE publish error"
			}
		}
		if revokeErr != nil {
			return "failed: policy revoke: " + revokeErr.Error()
		}
		slog.Info("JML: revoke_access success", "user_id", event.UserID)
		return "success"

	case "notify", "notify_manager":
		webhookURL, _ := action.Params["webhook_url"].(string)
		if webhookURL != "" {
			if err := e.sendWebhook(webhookURL, event, action); err != nil {
				slog.Error("JML: notify webhook failed", "error", err)
				return "failed: webhook error"
			}
		}
		// Also publish NATS event for notification consumers.
		if e.natsConn != nil {
			payload, _ := json.Marshal(map[string]any{
				"event":     "lifecycle.notify",
				"user_id":   event.UserID.String(),
				"action":    action.Type,
				"rule_name": rule.Name,
				"params":    action.Params,
			})
			e.natsConn.Publish("ggid.lifecycle.notify", payload)
		}
		slog.Info("JML: notify success", "user_id", event.UserID, "webhook", webhookURL)
		return "success"

	case "create_account":
		email, _ := event.UserAttrs["email"].(string)
		name, _ := event.UserAttrs["name"].(string)
		if email == "" {
			return "failed: missing email in event attrs"
		}
		slog.Info("JML: create_account", "user_id", event.UserID, "email", pii.MaskEmail(email), "name", name)
		// (#293 R119) honest failure instead of fabricated success,
		// mirroring the #260 R105 callPolicyAssignRole pattern: the
		// CreateUser wiring does not exist yet, so a joiner run for a
		// nonexistent user must not report a completed create phase.
		return "failed: account creation not performed: CreateUser wiring not implemented"

	case "disable_account":
		// (#293 R119) this arm previously reported success while
		// performing NO account disable (only an error-ignored NATS
		// publish) - a departing user's account stayed active while
		// the orchestrator read a completed offboarding. The session
		// revoke publish stays (real best-effort side effect, error
		// now checked), but the phase reports honest failure until
		// the DeactivateUser wiring lands.
		slog.Info("JML: disable_account", "user_id", event.UserID)
		if e.natsConn != nil {
			payload, _ := json.Marshal(map[string]any{
				"tenant_id": event.TenantID.String(),
				"user_id":   event.UserID.String(),
				"reason":    "lifecycle_disable_" + rule.Name,
			})
			if err := e.natsConn.Publish("ggid.session.revoke", payload); err != nil {
				slog.Error("JML: disable_account session revoke publish failed", "error", err)
			}
		}
		return "failed: account disable not performed: DeactivateUser wiring not implemented"

	default:
		return fmt.Sprintf("skipped: unknown action '%s'", action.Type)
	}
}

// callPolicyAssignRole calls the policy service internal API to assign a role.
func (e *JMLEngine) callPolicyAssignRole(tenantID, userID uuid.UUID, roleIDStr string) error {
	if e.policyURL == "" {
		// (#260 R105) honest failure instead of fabricated success: nothing
		// is configured (SetPolicyURL has no caller repo-wide), so reporting
		// the role as assigned would be a fabricated mutation record - and
		// the moment wiring lands this same path becomes real privilege
		// escalation if the caller gate is ever loosened.
		return fmt.Errorf("policy service not configured: role assignment not performed")
	}
	roleID, err := uuid.Parse(roleIDStr)
	if err != nil {
		return fmt.Errorf("invalid role_id: %s", roleIDStr)
	}
	body, _ := json.Marshal(map[string]any{
		"user_id":    userID.String(),
		"role_id":    roleID.String(),
		"tenant_id":  tenantID.String(),
		"scope_type": "global",
	})
	resp, err := jmlHTTPClient.Post(e.policyURL+"/api/v1/policies/roles/assign", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("policy assign returned %d", resp.StatusCode)
	}
	return nil
}

// callPolicyRevokeAll revokes all roles for a user.
func (e *JMLEngine) callPolicyRevokeAll(tenantID, userID uuid.UUID) error {
	if e.policyURL == "" {
		// (#260 R105) honest failure - see callPolicyAssignRole.
		return fmt.Errorf("policy service not configured: role revocation not performed")
	}
	body, _ := json.Marshal(map[string]any{
		"user_id":   userID.String(),
		"tenant_id": tenantID.String(),
	})
	resp, err := jmlHTTPClient.Post(e.policyURL+"/api/v1/policies/roles/revoke-all", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// sendWebhook sends a notification to an external webhook URL.
func (e *JMLEngine) sendWebhook(url string, event LifecycleEvent, action LifecycleAction) error {
	payload, _ := json.Marshal(map[string]any{
		"event":     "lifecycle_action",
		"user_id":   event.UserID.String(),
		"action":    action.Type,
		"params":    action.Params,
		"timestamp": time.Now().UTC(),
	})
	resp, err := jmlHTTPClient.Post(url, "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// handleJML routes JML lifecycle API endpoints (DB-backed).
// POST   /api/v1/identity/lifecycle/rules      — create rule
// GET    /api/v1/identity/lifecycle/rules      — list rules
// POST   /api/v1/identity/lifecycle/events     — process event (async)
// GET    /api/v1/identity/lifecycle/executions — list executions for a user
func (h *HTTPHandler) handleJML(w http.ResponseWriter, r *http.Request) {
	// (#294 R120) the OTHER live JML path: orchestrate was gated in
	// R119 but rules/events/executions never were - any tenant user
	// could INSERT lifecycle rules and trigger background processing.
	// The escalation legs are dead today (SetPolicyURL/SetNATSConn
	// have zero callers) but the poisoned rule base is a loaded gun
	// the moment that wiring lands.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if strings.HasSuffix(r.URL.Path, "/rules") {
		switch r.Method {
		case http.MethodPost:
			h.jmlCreateRule(w, r)
		case http.MethodGet:
			h.jmlListRules(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	if strings.HasSuffix(r.URL.Path, "/events") && r.Method == http.MethodPost {
		h.jmlProcessEvent(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/executions") && r.Method == http.MethodGet {
		h.jmlListExecutions(w, r)
		return
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (h *HTTPHandler) jmlCreateRule(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	// (#55 R28) Request struct with *bool, mirroring the sibling handler
	// /users/lifecycle/rules (lifecycle_handler.go:55-77): plain-bool decode
	// cannot distinguish omitted from explicit false, so the old heuristic
	// at this site silently force-enabled explicit `enabled:false` drafts -
	// and with matchConditions returning true for empty conditions
	// (jml_repo.go:146-149) such a "draft" hit every user on its trigger.
	var req struct {
		Name       string            `json:"name"`
		Trigger    string            `json:"trigger"`
		Conditions map[string]any    `json:"conditions"`
		Actions    []LifecycleAction `json:"actions"`
		Enabled    *bool             `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.Trigger == "" {
		writeJSONError(w, http.StatusBadRequest, "name and trigger are required")
		return
	}
	// (#606 R36) Conditions had no shape caps - a rule could carry an
	// arbitrarily wide map into the matcher (1MB body was the only bound).
	if len(req.Conditions) > 32 {
		writeJSONError(w, http.StatusBadRequest, "conditions support at most 32 entries")
		return
	}
	if len(req.Actions) > 16 {
		writeJSONError(w, http.StatusBadRequest, "actions support at most 16 entries")
		return
	}
	rule := LifecycleRule{
		TenantID:   tc.TenantID.String(),
		Name:       req.Name,
		Trigger:    req.Trigger,
		Conditions: req.Conditions,
		Actions:    req.Actions,
		Enabled:    true, // default only when omitted
	}
	if req.Enabled != nil {
		rule.Enabled = *req.Enabled
	}
	if err := h.lifecycleRepo.CreateRule(r.Context(), tc.TenantID, &rule); err != nil {
		slog.Error("jml rule create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to create rule")
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (h *HTTPHandler) jmlListRules(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	trigger := r.URL.Query().Get("trigger")
	rules, err := h.lifecycleRepo.ListRules(r.Context(), tc.TenantID, trigger)
	if err != nil {
		slog.Error("jml rule list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to list rules")
		return
	}
	if rules == nil {
		rules = []*LifecycleRule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "total": len(rules)})
}

func (h *HTTPHandler) jmlProcessEvent(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	var event LifecycleEvent
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	event.TenantID = tc.TenantID
	if h.lifecycleEngine == nil {
		writeJSON(w, http.StatusOK, map[string]any{"rules": []any{}, "count": 0})
		return
	}
	// (#55 R28) Detach from the request lifecycle: net/http cancels
	// r.Context() as soon as this handler returns, which raced every
	// background execution into "context canceled" - rules never ran and
	// lifecycle_executions never landed. Keep request-scoped values
	// (tenant/auth), drop the cancellation, bound the work.
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	go func() {
		defer cancel()
		// (#55 R29) A panic in ProcessEvent would take down the whole
		// identity process - HTTP PanicRecovery middleware does not cover
		// standalone goroutines.
		defer func() {
			if p := recover(); p != nil {
				slog.Error("JML background event processing panicked",
					"panic", p, "event_type", event.EventType, "user_id", event.UserID)
			}
		}()
		h.lifecycleEngine.ProcessEvent(bgCtx, event)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "processing"})
}

func (h *HTTPHandler) jmlListExecutions(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}
	var userID uuid.UUID
	if uidStr := r.URL.Query().Get("user_id"); uidStr != "" {
		userID, _ = uuid.Parse(uidStr)
	}
	execs, err := h.lifecycleRepo.ListExecutions(r.Context(), tc.TenantID, userID)
	if err != nil {
		slog.Error("jml execution list failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to list executions")
		return
	}
	if execs == nil {
		execs = []*LifecycleExecution{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"executions": execs, "total": len(execs)})
}
