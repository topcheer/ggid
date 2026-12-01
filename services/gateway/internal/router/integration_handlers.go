package router

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	pkgmiddleware "github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/rbac"
	"github.com/ggid/ggid/services/gateway/internal/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// --- Webhook Event Catalog ---

// WebhookEventCatalogEntry describes a subscribable event.
type WebhookEventCatalogEntry struct {
	Type           string         `json:"type"`
	Description    string         `json:"description"`
	Category       string         `json:"category"`
	PayloadExample map[string]any `json:"payload_example"`
}

var webhookEventCatalog = []WebhookEventCatalogEntry{
	{
		Type: "user.created", Category: "identity",
		Description: "Fired when a new user is created",
		PayloadExample: map[string]any{
			"event":     "user.created",
			"tenant_id": "example-tenant-id",
			"user_id":   "550e8400-e29b-41d4-a716-446655440000",
			"username":  "john.doe",
			"email":     "john@example.com",
			"timestamp": "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "user.deleted", Category: "identity",
		Description: "Fired when a user is deleted",
		PayloadExample: map[string]any{
			"event":     "user.deleted",
			"tenant_id": "example-tenant-id",
			"user_id":   "550e8400-e29b-41d4-a716-446655440000",
			"timestamp": "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "auth.login.success", Category: "auth",
		Description: "Fired on successful user login",
		PayloadExample: map[string]any{
			"event":      "auth.login.success",
			"tenant_id":  "example-tenant-id",
			"user_id":    "550e8400-e29b-41d4-a716-446655440000",
			"ip_address": "192.168.1.100",
			"timestamp":  "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "auth.login.failed", Category: "auth",
		Description: "Fired on failed login attempt",
		PayloadExample: map[string]any{
			"event":      "auth.login.failed",
			"tenant_id":  "example-tenant-id",
			"username":   "john.doe",
			"ip_address": "192.168.1.100",
			"reason":     "invalid_credentials",
			"timestamp":  "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "session.revoked", Category: "auth",
		Description: "Fired when a session is revoked (admin, password change, posture drop)",
		PayloadExample: map[string]any{
			"event":     "session.revoked",
			"tenant_id": "example-tenant-id",
			"user_id":   "550e8400-e29b-41d4-a716-446655440000",
			"reason":    "password_change",
			"timestamp": "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "role.assigned", Category: "identity",
		Description: "Fired when a role is assigned to a user",
		PayloadExample: map[string]any{
			"event":       "role.assigned",
			"tenant_id":   "example-tenant-id",
			"user_id":     "550e8400-e29b-41d4-a716-446655440000",
			"role":        "admin",
			"assigned_by": "550e8400-e29b-41d4-a716-446655440001",
			"timestamp":   "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "policy.violation", Category: "policy",
		Description: "Fired when a policy violation is detected (SoD, CAE, privilege creep)",
		PayloadExample: map[string]any{
			"event":     "policy.violation",
			"tenant_id": "example-tenant-id",
			"type":      "sod_violation",
			"user_id":   "550e8400-e29b-41d4-a716-446655440000",
			"severity":  "high",
			"detail":    "User holds admin + auditor roles",
			"timestamp": "2026-01-15T10:30:00Z",
		},
	},
	{
		Type: "delegation.created", Category: "auth",
		Description: "Fired when a user delegates permissions to another user",
		PayloadExample: map[string]any{
			"event":        "delegation.created",
			"tenant_id":    "example-tenant-id",
			"delegator_id": "550e8400-e29b-41d4-a716-446655440000",
			"delegatee_id": "550e8400-e29b-41d4-a716-446655440001",
			"scopes":       []string{"read", "write"},
			"timestamp":    "2026-01-15T10:30:00Z",
		},
	},
}

// handleWebhookCatalog returns the catalog of subscribable webhook events.
// GET /api/v1/webhooks/events/catalog
func (gw *Gateway) handleWebhookCatalog(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events": webhookEventCatalog,
		"count":  len(webhookEventCatalog),
	})
}

// --- Admin Bootstrap ---

// BootstrapRequest is the body for POST /api/v1/system/bootstrap.
type BootstrapRequest struct {
	AdminUsername      string `json:"admin_username"`
	AdminEmail         string `json:"admin_email"`
	AdminPassword      string `json:"admin_password"`
	TenantName         string `json:"tenant_name"`
	WebAuthnRPID       string `json:"webauthn_rp_id"`
	WebAuthnOrigins    string `json:"webauthn_origins"`
	ConsoleRedirectURI string `json:"console_redirect_uri"`
}

// newBootstrapJSONRequest builds a JSON bootstrap hop that bypasses the
// gateway's proxy Director and signs it with the relay HMAC (see signRelay).
//
// (#339 R151) identity/auth mount RelayAuthPathOnly (#233): any request that
// bypasses the Director (which signs every relayed request) hits the relay
// gate and dies 403 on secret-bearing (helm) deployments - fresh-install
// bootstrap was broken end to end.
func (gw *Gateway) newBootstrapJSONRequest(ctx context.Context, method, url string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	gw.signRelay(req)
	return req, nil
}

// signRelay signs an outbound bootstrap hop with the relay HMAC when a shared
// secret is configured. The gate ALWAYS enforces (LoadInternalSecret falls
// back to "dev-internal-secret" under GGID_ENV=test/dev, so there is no
// secret-less relay gate in practice); a gateway with no secret simply has
// its unsigned hops refused.
//
// ORDER MATTERS: relayPayloadFromReq binds X-User-ID / X-Tenant-ID / X-Scopes /
// X-User-Role / X-Is-Admin / X-User-Scopes into the HMAC, so every identity
// header must be set on req BEFORE this call - a header added afterwards
// makes the receiver recompute a different payload and 403 with "invalid
// relay signature" (caught by TestBootstrap_TenantCreateCarriesPlatformAdminScope).
func (gw *Gateway) signRelay(req *http.Request) {
	if len(gw.internalSecret) > 0 {
		pkgmiddleware.SignRelayRequest(req, gw.internalSecret)
	}
}

// newBootstrapTenantRequest builds the first-tenant hop to identity.
//
// (#959 R59) identity's tenantCreate demands platform:admin in X-Scopes
// (closing the ungated enterprise-plan self-assignment). Before any admin
// exists the ONLY caller that can mint the first tenant is handleSystemBootstrap,
// which is itself gated (loopback / bootstrap token) and runs solely while the
// system has zero granted admins (fail-closed DB guard) - so the gateway
// vouches for the scope here, exactly as its proxy Director does for
// authenticated platform admins. Fresh-install bootstrap was 403ing end to
// end on the tenant step without it.
func (gw *Gateway) newBootstrapTenantRequest(ctx context.Context, identityURL string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, identityURL+"/api/v1/tenants", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// Must precede signRelay: X-Scopes is part of the signed payload.
	req.Header.Set("X-Scopes", "platform:admin")
	gw.signRelay(req)
	return req, nil
}

// serviceURL returns the backend URL for a given service prefix.
func (gw *Gateway) serviceURL(prefix string) string {
	if gw.cfg != nil && gw.cfg.Routes != nil {
		if url, ok := gw.cfg.Routes[prefix]; ok {
			return url
		}
	}
	return "http://localhost:9001" // fallback to auth default
}

// handleSystemBootstrap initializes the system with admin + tenant + roles.
// POST /api/v1/system/bootstrap
//
// This is a one-time setup endpoint. It creates:
// - Default tenant
// - Admin user with full permissions
// - Default roles (admin, viewer, auditor)
// - Default policies (password policy, SoD rules)
// Returns admin token + tenant ID.
// buildConsoleRedirectURIs (#328 R142) derives the gcid-console seed's
// redirect_uris: an explicitly provided absolute console_redirect_uri wins
// (scheme must be http/https - same rule as DCR validation); otherwise both
// scheme variants of the bootstrap request's Host are registered, since the
// shipped deployment serves the console same-origin with the gateway and the
// console's authorize/passwordless flows always send
// <origin>/auth/callback. NEVER empty: OAuthClient.ValidateRedirectURI is
// strict exact-membership with no public-client bypass
// (domain/models.go:97), so an empty list makes every authorize 400
// 'redirect_uri not registered'.
func buildConsoleRedirectURIs(explicit, requestHost string) []string {
	if explicit != "" {
		if p, err := url.Parse(explicit); err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != "" {
			return []string{explicit}
		}
	}
	host := requestHost
	if host == "" {
		host = "localhost"
	}
	return []string{"https://" + host + "/auth/callback", "http://" + host + "/auth/callback"}
}

func (gw *Gateway) handleSystemBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeGatewayJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Security: block bootstrap if system is already initialized.
	// The DB check below is the single authoritative test (#323 R136: a
	// tenant AND a granted admin); the in-memory flag is not consulted for
	// the 409 (see the note after the mutex).
	// (#111 R47) serialize the WHOLE flow: the flag was read without the
	// mutex (data race) and two concurrent POSTs both passed the DB
	// check, creating duplicate tenants/admins. Holding quickstartMu
	// across check->create->flag-set makes bootstrap single-flight.
	// (#230 R92) AUTHENTICATION GATE. This endpoint mints a platform-admin
	// and was previously reachable unauthenticated from any network: the
	// only defenses were the tenant-count check and a per-process flag.
	// Now: (a) a BOOTSTRAP_TOKEN, when configured, must be presented via
	// the X-Bootstrap-Token header (constant-time compare); (b) with no
	// token configured, only loopback callers may bootstrap - the shipped
	// bootstrap script reaches identity in-cluster (kubectl exec), so no
	// legitimate remote flow needs the gateway path open.
	token := os.Getenv("GGID_BOOTSTRAP_TOKEN")
	if token != "" {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Bootstrap-Token")), []byte(token)) != 1 {
			writeGatewayJSONError(w, r, http.StatusForbidden, "bootstrap token required")
			return
		}
	} else {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			writeGatewayJSONError(w, r, http.StatusForbidden, "bootstrap is only available from loopback; set GGID_BOOTSTRAP_TOKEN to enable remote bootstrap")
			return
		}
	}

	quickstartMu.Lock()
	defer quickstartMu.Unlock()
	// (#323 R136 follow-up) no in-memory fast path. quickstartInitialized is
	// only a positive cache (set when the DB criterion held once, or when a
	// bootstrap completes) and is never invalidated when the last granted
	// admin is later deleted, so it kept 409-locking this resume path until
	// the process restarted - the unrecoverable lockout R136 closes,
	// observed on the cluster (tenant=1, users=0, every bootstrap 409).
	// The DB check below runs on every call; it is fail-closed and the
	// endpoint is loopback/token gated, so the cost is bounded.

	// Validate request body fields BEFORE DB check (so missing fields return 400, not 503)
	var req BootstrapRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AdminUsername == "" || req.AdminEmail == "" || req.AdminPassword == "" {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_username, admin_email, and admin_password are required")
		return
	}
	// (#321 R135) mirror the downstream contracts (identity tenantCreate
	// #317 caps, auth register rules) so first-install mistakes get a 400
	// naming the field instead of a misleading 500 from a swallowed
	// downstream rejection.
	if req.TenantName != "" && len(req.TenantName) > 100 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "tenant_name too long (max 100)")
		return
	}
	if len(req.AdminUsername) < 3 || len(req.AdminUsername) > 64 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_username must be 3-64 characters")
		return
	}
	u := req.AdminUsername
	if c := u[0]; c == '.' || c == '-' || c == '_' {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_username must not start with a special character")
		return
	}
	if c := u[len(u)-1]; c == '.' || c == '-' || c == '_' {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_username must not end with a special character")
		return
	}
	if len(req.AdminEmail) > 255 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_email too long (max 255)")
		return
	}
	if len(req.AdminPassword) < 8 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_password must be at least 8 characters")
		return
	}

	// DB check: if tenants exist, system is already bootstrapped
	var dbURL string
	if gw.cfg != nil {
		dbURL = gw.cfg.DatabaseURL
	}
	if dbURL == "" {
		writeGatewayJSONError(w, r, http.StatusServiceUnavailable, "database not configured")
		return
	}
	// (#230 R92) DB check is FAIL-CLOSED: the previous `if err == nil`
	// with no else treated a DB outage as "not initialized" - an
	// unauthenticated caller could then resolve an existing tenant and
	// register an attacker user with platform:admin while the DB was
	// flapping. An unreachable or unreadable DB now refuses bootstrap.
	tenantCount, grantedAdmins, stateErr := gw.bootstrapDBState(r.Context())
	if stateErr != nil {
		slog.Warn("bootstrap: DB state probe failed; refusing (fail-closed)", "error", stateErr)
		msg := "database unreachable; bootstrap refused"
		if errors.Is(stateErr, errBootstrapDBUnreadable) {
			msg = "database unreadable; bootstrap refused"
		}
		writeGatewayJSONError(w, r, http.StatusServiceUnavailable, msg)
		return
	}
	// (#323 R136) initialized = a tenant exists AND an admin holds a granted
	// role. A tenant with ZERO granted admins is an INCOMPLETE bootstrap
	// (e.g. register succeeded then the provisioning tx failed/rolled back) -
	// refusing with 409 there is the unrecoverable lockout this resume path
	// closes; bootstrap continues and the tenant/user steps resume via their
	// already-exists handling below.
	if tenantCount > 0 && grantedAdmins > 0 {
		quickstartInitialized = true
		writeGatewayJSONError(w, r, http.StatusConflict, "System is already initialized. Use admin login to create new tenants via /api/v1/tenants.")
		return
	}
	if tenantCount > 0 && grantedAdmins == 0 {
		slog.Warn("bootstrap: tenant exists with zero granted admins - resuming incomplete bootstrap")
	}

	// Proceed with bootstrap (req already parsed and validated above)
	if len(req.AdminPassword) < 8 {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "admin_password must be at least 8 characters")
		return
	}

	if req.TenantName == "" {
		req.TenantName = "Default Organization"
	}

	// Step 1: Create tenant record in DB via identity service.
	// The identity service generates a real UUID — no hardcoded tenant IDs.
	var tenantID uuid.UUID
	identityURL := gw.serviceURL("/api/v1/users")
	client := &http.Client{Timeout: 10 * time.Second}

	tenantBody, _ := json.Marshal(map[string]string{
		"name": req.TenantName,
		"slug": "default",
	})
	tenantReq, err := gw.newBootstrapTenantRequest(r.Context(), identityURL, tenantBody)
	if err != nil {
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to build tenant request")
		return
	}
	tenantResp, err := client.Do(tenantReq)
	if err != nil {
		slog.Error("bootstrap: create tenant failed", "error", err)
	} else {
		tenantRespBody, _ := io.ReadAll(io.LimitReader(tenantResp.Body, 2<<20))
		tenantResp.Body.Close()
		// (#321 R135) a downstream rejection (e.g. name too long per #317)
		// must surface as its 4xx, not fall into resolve-by-slug and die as
		// a misleading 500 on a fresh DB. (#323 R136) 409 Conflict is the
		// already-exists resume case (incomplete-bootstrap retry) - it must
		// fall through to the resolve-by-slug path below, not abort.
		if tenantResp.StatusCode >= 400 && tenantResp.StatusCode != http.StatusConflict {
			slog.Error("bootstrap: create tenant rejected", "status", tenantResp.StatusCode, "body", string(tenantRespBody))
			writeGatewayJSONError(w, r, http.StatusBadRequest, "failed to create tenant: "+string(tenantRespBody))
			return
		}
		slog.Info("bootstrap: tenant created", "status", tenantResp.StatusCode)
		// Parse the tenant ID from the response.
		var tenantResult map[string]any
		if json.Unmarshal(tenantRespBody, &tenantResult) == nil {
			if idStr, ok := tenantResult["tenant_id"].(string); ok {
				if parsed, err := uuid.Parse(idStr); err == nil {
					tenantID = parsed
				}
			}
		}
	}

	// If tenant creation failed (e.g., already exists), resolve by slug.
	if tenantID == uuid.Nil {
		resolveReq, _ := http.NewRequestWithContext(r.Context(), "GET", identityURL+"/api/v1/tenants/resolve?slug=default", nil)
		// (#339 R151) whitelisted today, but sign uniformly so a future
		// whitelist tightening cannot silently break bootstrap resume.
		if len(gw.internalSecret) > 0 {
			pkgmiddleware.SignRelayRequest(resolveReq, gw.internalSecret)
		}
		resolveResp, err := client.Do(resolveReq)
		if err == nil {
			resolveBody, _ := io.ReadAll(io.LimitReader(resolveResp.Body, 2<<20))
			resolveResp.Body.Close()
			var resolveResult map[string]any
			if json.Unmarshal(resolveBody, &resolveResult) == nil {
				if idStr, ok := resolveResult["tenant_id"].(string); ok {
					if parsed, err := uuid.Parse(idStr); err == nil {
						tenantID = parsed
					}
				}
			}
		}
	}

	if tenantID == uuid.Nil {
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to create or resolve tenant")
		return
	}

	// Step 2: Register admin user via auth service.
	authURL := gw.serviceURL("/api/v1/auth")

	regBody, _ := json.Marshal(map[string]string{
		"username":  req.AdminUsername,
		"email":     req.AdminEmail,
		"password":  req.AdminPassword,
		"name":      req.AdminUsername,
		"tenant_id": tenantID.String(),
	})
	// (#339 R151, follow-up) the register call was the one bootstrap hop still
	// unsigned: client.Post bypasses the Director, so on secret-bearing (helm)
	// deployments auth's relay gate rejects it with the same 403 that broke
	// the tenant step. Build it like its siblings.
	regReq, err := gw.newBootstrapJSONRequest(r.Context(), http.MethodPost, authURL+"/api/v1/auth/register", regBody)
	if err != nil {
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to build register request")
		return
	}
	regResp, err := client.Do(regReq)
	if err != nil {
		slog.Error("bootstrap: register call failed", "error", err)
		writeGatewayJSONError(w, r, http.StatusBadGateway, "auth service unavailable")
		return
	}
	regRespBody, _ := io.ReadAll(io.LimitReader(regResp.Body, 2<<20))
	regResp.Body.Close()

	if regResp.StatusCode == http.StatusConflict {
		// User already exists — try login directly instead of returning early.
		slog.Info("bootstrap: user already exists", "username", req.AdminUsername)
	} else if regResp.StatusCode != http.StatusCreated {
		// (#321 R135) a 4xx from register (username/email/password rules,
		// tenant policy) is a client error - relay as 400, not a 500.
		if regResp.StatusCode >= 400 && regResp.StatusCode < 500 {
			writeGatewayJSONError(w, r, http.StatusBadRequest, "failed to register admin: "+string(regRespBody))
			return
		}
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to register admin: "+string(regRespBody))
		return
	}

	var regResult map[string]any
	json.Unmarshal(regRespBody, &regResult)
	adminUserID, _ := regResult["user_id"].(string)
	// (#323 R136) on an incomplete-bootstrap retry register 409s (user row
	// persists from the previous attempt); the conflict response carries no
	// user_id, so resolve it by username - without it the grant block would
	// silently skip and bootstrap would "succeed" without any granted admin.
	if adminUserID == "" && regResp.StatusCode == http.StatusConflict && dbURL != "" {
		var idStr string
		lconn, lerr := pgx.Connect(r.Context(), dbURL)
		if lerr != nil {
			// (#324 V2 R138) previously swallowed: an unresolvable user_id made
			// the grant block silently skip while the tx still committed - a
			// zero-grant 201 with admin_user_id backfilled after commit.
			slog.Error("bootstrap: resume user lookup could not connect", "error", lerr)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to resolve existing admin for bootstrap resume")
			return
		}
		qerr := lconn.QueryRow(r.Context(),
			`SELECT u.id::text FROM users u WHERE u.tenant_id = $1 AND u.username = $2 LIMIT 1`,
			tenantID, req.AdminUsername).Scan(&idStr)
		lconn.Close(r.Context())
		if qerr != nil {
			slog.Error("bootstrap: resume user lookup failed", "error", qerr)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to resolve existing admin for bootstrap resume")
			return
		}
		if _, perr := uuid.Parse(idStr); perr != nil {
			slog.Error("bootstrap: resume user lookup returned a non-UUID id", "user_id", idStr)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to resolve existing admin for bootstrap resume")
			return
		}
		adminUserID = idStr
		slog.Info("bootstrap: resolved existing admin user for resume", "user_id", idStr)
	}
	// (#323 R136) compensation for the fatal provisioning arms below: the
	// tx rolls roles/grants back itself, but the USER row was committed via
	// the register HTTP call BEFORE the tx began - leaving it behind (with
	// the tenant-count/granted-admin guard now resuming) would make register
	// 409 on retry; the resume lookup above covers that too, so this sweep
	// is best-effort defense (mirror the identity twin's compensation set).
	cctx := context.WithoutCancel(r.Context())
	compensateUser := func(stage string, ferr error) {
		slog.Error("bootstrap: "+stage+" failed - compensating (deleting registered admin user) so bootstrap can retry", "error", ferr)
		if cconn, ccerr := pgx.Connect(cctx, dbURL); ccerr == nil {
			if id, perr := uuid.Parse(adminUserID); perr == nil {
				for _, q := range []string{
					`DELETE FROM user_roles WHERE user_id = $1`,
					`DELETE FROM credentials WHERE user_id = $1`,
					`DELETE FROM user_emails WHERE user_id = $1`,
					`DELETE FROM users WHERE id = $1`,
				} {
					if _, derr := cconn.Exec(cctx, q, id); derr != nil {
						slog.Error("bootstrap: user compensation step failed (resume path will resolve by username)", "query", q, "error", derr)
					}
				}
			}
			cconn.Close(cctx)
		}
	}

	// Step 2b+2c (#319 R134): create default roles, grant the bootstrap admin
	// platform:admin + tenant:admin, and seed role_permissions - all via
	// direct SQL. The previous code called POST /api/v1/roles (which is not
	// registered on identity's mux - 404) and POST .../users/{id}/roles with
	// role_id set to the role KEY string where the API requires a UUID (400),
	// without the X-User-ID actor header (400), and self-assignment is
	// forbidden (403) - a triple-dead grant logged as "role assigned" at ANY
	// status, leaving the first admin with zero roles over Success:true and
	// no recovery path (re-run 409s). Everything below is FATAL: a partial
	// grant is the same lockout.
	if dbURL == "" {
		slog.Error("bootstrap: gateway has no database URL - cannot grant the bootstrap admin roles")
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "gateway database not configured; bootstrap cannot provision admin roles")
		return
	}
	conn, cerr := pgx.Connect(r.Context(), dbURL)
	if cerr != nil {
		slog.Error("bootstrap: failed to connect for role provisioning", "error", cerr)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to provision admin roles")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))

	// (#322 R135) one transaction for the whole provisioning block: every
	// statement previously autocommitted, so a client disconnect
	// (r.Context() cancel) mid-block aborted the in-flight statement but
	// KEPT the earlier ones - roles landed without grants/seed, retry 409s
	// at the tenant guard, manual SQL recovery. With the tx a cancel rolls
	// everything back atomically and bootstrap stays retryable; the
	// deferred rollback uses a detached context so it still runs after the
	// request ctx is gone (pgx rejects ops on a canceled ctx).
	tx, tberr := conn.Begin(r.Context())
	if tberr != nil {
		slog.Error("bootstrap: failed to begin provisioning transaction", "error", tberr)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to provision admin roles")
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context())) // no-op after Commit

	if _, err = tx.Exec(r.Context(),
		`INSERT INTO roles (tenant_id, key, name, description, system_role)
		 VALUES
		   ($1, 'platform:admin', 'Platform Administrator', 'Full platform access', true),
		   ($1, 'tenant:admin', 'Tenant Administrator', 'Full tenant access', true),
		   ($1, 'tenant:auditor', 'Tenant Auditor', 'Read-only audit access', true),
		   ($1, 'user:self', 'User', 'Standard user with self-service access', true)
		 ON CONFLICT DO NOTHING`,
		tenantID); err != nil {
		slog.Error("bootstrap: failed to create default roles", "error", err)
		compensateUser("default roles insert", err)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to create default roles")
		return
	}

	// Grant platform:admin + tenant:admin directly (the HTTP assign API is
	// unusable for bootstrap: UUID + actor + no-self-assign contract).
	if adminUserID != "" {
		adminUserUUID, uerr := uuid.Parse(adminUserID)
		if uerr != nil {
			slog.Error("bootstrap: register response carried no usable user_id", "user_id", adminUserID)
			compensateUser("admin user_id parse", uerr)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to grant admin roles")
			return
		}
		for _, roleKey := range []string{"platform:admin", "tenant:admin"} {
			if _, gerr := tx.Exec(r.Context(),
				// (#961 family, R60) 'organization' is the ENUM member; the
				// 'tenant' literal made every bootstrap admin grant fail
				// with 22P01 and the whole bootstrap compensate+500.
				`INSERT INTO user_roles (user_id, role_id, scope_type, scope_id, granted_by)
				 SELECT $1, r.id, 'organization', $2, $1 FROM roles r
				 WHERE r.tenant_id = $2 AND r.key = $3
				 ON CONFLICT DO NOTHING`,
				adminUserUUID, tenantID, roleKey); gerr != nil {
				slog.Error("bootstrap: failed to grant admin role", "role", roleKey, "error", gerr)
				compensateUser("admin role grant", gerr)
				writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to grant admin roles")
				return
			}
		}
		// Verify the grant landed rows - a silent 0-row Exec (e.g. role row
		// missing) must not pass.
		var grantedCount int
		if verr := tx.QueryRow(r.Context(),
			`SELECT count(*) FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2`, adminUserUUID, tenantID).Scan(&grantedCount); verr != nil || grantedCount < 2 {
			slog.Error("bootstrap: admin role grant verification failed", "count", grantedCount, "error", verr)
			compensateUser("grant verification", verr)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to grant admin roles")
			return
		}
	}

	// Seed role_permissions - TENANT-scoped (the previous cross-tenant WHERE
	// r.key=$1 seeded every tenant's lookalike roles) and fatal on error,
	// with a post-seed COUNT (the sa-255 hardening the identity twin has).
	if serr := rbac.EnsureSystemPermissions(r.Context(), rbac.NewPgxTx(tx)); serr != nil {
		slog.Error("bootstrap: failed to ensure permission catalog", "error", serr)
	}
	// (#493 R281) was a per-key Exec loop (10-30 round trips per tenant
	// bootstrap); set-based UNNEST instead - direct copy of the identity
	// twin fix (#449 R236 sa-100: clause order matters, UNNEST precedes
	// the JOIN whose ON references u.pk).
	for roleKey, permKeys := range rbac.DefaultRolePermissionKeys() {
		{
			if _, eerr := tx.Exec(r.Context(),
				`INSERT INTO role_permissions (role_id, permission_id)
				 SELECT r.id, p.id
				 FROM roles r
				 CROSS JOIN UNNEST($2::text[]) AS u(pk)
				 JOIN permissions p ON p.key = u.pk
				 WHERE r.tenant_id = $1 AND r.key = $3
				 ON CONFLICT DO NOTHING`,
				tenantID, permKeys, roleKey); eerr != nil {
				slog.Error("bootstrap: role-permission seed failed", "role", roleKey, "error", eerr)
				compensateUser("role-permission seed", eerr)
				writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to seed role permissions")
				return
			}
		}
	}
	var adminPermCount int
	if verr := tx.QueryRow(r.Context(),
		`SELECT count(*) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		 WHERE r.tenant_id = $1 AND r.key = 'tenant:admin'`, tenantID).Scan(&adminPermCount); verr != nil || adminPermCount == 0 {
		slog.Error("bootstrap: role-permission seed verification failed", "count", adminPermCount, "error", verr)
		compensateUser("seed verification", verr)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to seed role permissions")
		return
	}
	// Step 3 (#324 R138): seed the OAuth client the Console ACTUALLY uses.
	// The previous Step 3 was a dead arm: it DCR-registered a random
	// 'GGID Console' client whose default redirect URI ('/auth/callback',
	// relative) is ALWAYS rejected by DCR validation (dcr.go requires an
	// absolute http/https URI) - non-fatal, so bootstrap "succeeded" - and
	// even on success the returned client_id was only logged, never returned
	// or consumed; the Console hardcodes client_id 'gcid-console'
	// (login/page.tsx, api.ts refresh grant, passwordless-login.tsx) and the
	// router pre-auths /oauth/clients/gcid-console, so a pure-UI bootstrap
	// left that row nonexistent and the first admin hit invalid_client on
	// the very first login. The only correct seeder was the deploy script's
	// SQL. Mirror that INSERT here, inside the provisioning tx (atomic with
	// the grants), idempotent on (tenant_id, client_id). Note: identity's
	// CIAM register seeds 'ggid-console' (double-g) - a different string the
	// console never uses; both spellings now seed side by side harmlessly
	// via ON CONFLICT DO NOTHING.
	// (#328 R142) redirect_uris must be REAL URIs, never empty: authorize
	// validates strict exact-membership (no public-client bypass), and the
	// R138 seed's ARRAY[]::text[] left the OIDC authorization_code +
	// passwordless flows 400-dead after bootstrap - the #324 fix had only
	// moved the failure from invalid_client to invalid_redirect_uri.
	consoleRedirectURIs := buildConsoleRedirectURIs(req.ConsoleRedirectURI, r.Host)
	if _, oerr := tx.Exec(r.Context(),
		`INSERT INTO oauth_clients (tenant_id, client_id, client_secret_hash, name, type, grant_types, response_types, redirect_uris, scopes, token_endpoint_auth_method, enabled)
		 SELECT $1, 'gcid-console', '', 'GGID Console', 'public',
		   ARRAY['password','authorization_code','refresh_token'],
		   ARRAY['code'], $2::text[],
		   ARRAY['openid','profile','email','offline_access'],
		   'none', true
		 WHERE NOT EXISTS (SELECT 1 FROM oauth_clients WHERE tenant_id = $1 AND client_id = 'gcid-console')`,
		tenantID, consoleRedirectURIs); oerr != nil {
		slog.Error("bootstrap: console client seed failed", "error", oerr)
		compensateUser("console client seed", oerr)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to seed console OAuth client")
		return
	}
	slog.Info("bootstrap: console OAuth client gcid-console seeded (public, PKCE)")

	if comerr := tx.Commit(r.Context()); comerr != nil {
		slog.Error("bootstrap: failed to commit provisioning transaction", "error", comerr)
		compensateUser("provisioning commit", comerr)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to provision admin roles")
		return
	}
	slog.Info("bootstrap: roles created, admin granted, role-permissions seeded", "admin_permissions", adminPermCount)

	// Step 4: Verify admin credentials via /api/v1/auth/verify (no token issuance).
	verifyBody, _ := json.Marshal(map[string]string{
		"username":  req.AdminUsername,
		"password":  req.AdminPassword,
		"tenant_id": tenantID.String(),
	})
	verifyReq, _ := http.NewRequestWithContext(r.Context(), "POST", authURL+"/api/v1/auth/verify", bytes.NewReader(verifyBody))
	verifyReq.Header.Set("Content-Type", "application/json")
	verifyReq.Header.Set("X-Tenant-ID", tenantID.String())
	// (#339 R151) auth's relay whitelist is health-only: /api/v1/auth/verify
	// requires the same relay signature as identity's non-health paths.
	if len(gw.internalSecret) > 0 {
		pkgmiddleware.SignRelayRequest(verifyReq, gw.internalSecret)
	}
	verifyResp, err := client.Do(verifyReq)
	if err != nil {
		writeGatewayJSONError(w, r, http.StatusBadGateway, "credential verification failed")
		return
	}
	verifyRespBody, _ := io.ReadAll(io.LimitReader(verifyResp.Body, 2<<20))
	verifyResp.Body.Close()
	var verifyResult map[string]any
	json.Unmarshal(verifyRespBody, &verifyResult)
	if adminUserID == "" {
		adminUserID, _ = verifyResult["user_id"].(string)
	}

	slog.Info("bootstrap: admin verified", "username", req.AdminUsername, "status", verifyResp.StatusCode)

	// Mark system as initialized.
	quickstartInitialized = true

	// Save WebAuthn config to DB (if provided)
	if req.WebAuthnRPID != "" {
		origins := []string{}
		if req.WebAuthnOrigins != "" {
			for _, o := range strings.Split(req.WebAuthnOrigins, ",") {
				origins = append(origins, strings.TrimSpace(o))
			}
		}
		if len(origins) == 0 {
			origins = []string{"https://" + req.WebAuthnRPID}
		}
		configJSON, _ := json.Marshal(map[string]any{
			"rp_id":      req.WebAuthnRPID,
			"rp_origins": origins,
			"rp_name":    req.TenantName,
		})
		dbURL := gw.cfg.DatabaseURL
		if dbURL == "" {
			// (#629 R44) was a bare return AFTER the initialized flag was
			// set: retry got 409-locked with the config silently lost.
			quickstartInitialized = false
			writeGatewayJSONError(w, r, http.StatusServiceUnavailable, "database not configured")
			return
		}
		// (#629 R44) connect/exec failures were silently skipped and the
		// success log was unconditional - a fabricated "saved" + 201 while
		// the retry path was 409-locked (unrecoverable loss). Fail honest
		// and roll the flag back so bootstrap can be retried.
		conn, cerr := pgx.Connect(r.Context(), dbURL)
		if cerr != nil {
			quickstartInitialized = false
			writeGatewayJSONError(w, r, http.StatusServiceUnavailable, "database unavailable for webauthn config")
			return
		}
		if _, xerr := conn.Exec(r.Context(),
			`INSERT INTO sys_config (key, value) VALUES ('webauthn_config', $1)
			 ON CONFLICT (key) DO UPDATE SET value = $1`,
			configJSON); xerr != nil {
			conn.Close(r.Context())
			quickstartInitialized = false
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to persist webauthn config")
			return
		}
		conn.Close(r.Context())
		slog.Info("bootstrap: WebAuthn config saved", "rp_id", req.WebAuthnRPID)
	}

	writeGatewayJSON(w, http.StatusCreated, map[string]any{
		"status":         "bootstrapped",
		"tenant_id":      tenantID.String(),
		"tenant_name":    req.TenantName,
		"admin_user_id":  adminUserID,
		"admin_username": req.AdminUsername,
		"message":        "System initialized successfully. Use the Console login page to authenticate via OAuth.",
		"next_steps": []string{
			"Navigate to the Console login page to authenticate",
			"POST /api/v1/users to create more users (requires Console login)",
			"GET /api/v1/system/health to check system status",
		},
	})
}

// --- Tenant Provisioning ---

// (#7) handleTenantCreate and handleTenantList were removed: they were
// dead code (create/list are proxied to the identity service via the
// /api/v1/tenants proxy route) and handleTenantCreate returned 201 Created
// with a fabricated api_key after DB failures. See issue #7.

// isValidTenantRef reports whether s is a plausible tenant identifier:
// UUID or slug (^[a-z0-9][a-z0-9-]{0,63}$). SECURITY (#6): bounds the
// value shipped to Postgres and blocks path traversal before DB connect.
var tenantRefRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,63}$`)

func isValidTenantRef(s string) bool {
	if len(s) > 64 {
		return false
	}
	if _, err := uuid.Parse(s); err == nil {
		return true
	}
	return tenantRefRe.MatchString(s)
}

// handleTenantDetail returns tenant details + usage stats from DB.
// GET/DELETE /api/v1/tenants/:id
func (gw *Gateway) handleTenantDetail(w http.ResponseWriter, r *http.Request) {
	tenantIDStr := strings.TrimPrefix(r.URL.Path, "/api/v1/tenants/")
	if tenantIDStr == "" {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "tenant_id required")
		return
	}
	// SECURITY (#6): validate format before DB work - must be UUID or slug.
	// Prevents oversized/path-traversal strings reaching Postgres bind params.
	if !isValidTenantRef(tenantIDStr) {
		writeGatewayJSONError(w, r, http.StatusBadRequest, "invalid tenant_id format")
		return
	}

	// SECURITY (#3/#6): tenant detail (GET) and deletion (DELETE) expose
	// cross-tenant data - both require platform:admin. Checked before any
	// DB work so unauthorized callers never reach the query.
	if (r.Method == http.MethodDelete || r.Method == http.MethodGet) && !gw.hasPlatformAdminScope(r) {
		writeGatewayJSONError(w, r, http.StatusForbidden, "platform:admin scope required")
		return
	}

	dbURL := gw.cfg.DatabaseURL
	if dbURL == "" {
		writeGatewayJSONError(w, r, http.StatusServiceUnavailable, "database not configured")
		return
	}
	conn, err := pgx.Connect(r.Context(), dbURL)
	if err != nil {
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "DB connection failed")
		return
	}
	defer conn.Close(r.Context())
	// SECURITY (#3): derive RLS context from verified JWT claims, not spoofable header.
	// (#8) If SET fails the query result is untrustworthy (no RLS context) - fail loud.
	if _, err := conn.Exec(r.Context(), `SET app.tenant_id = $1`, middleware.ExtractJWTClaims(r).TenantID); err != nil {
		slog.Error("tenant detail: SET app.tenant_id failed", "error", err)
		writeGatewayJSONError(w, r, http.StatusInternalServerError, "failed to set tenant context")
		return
	}

	if r.Method == http.MethodDelete {
		_, err := conn.Exec(r.Context(), `DELETE FROM tenants WHERE id::text = $1 OR slug = $1`, tenantIDStr)
		if err != nil {
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "delete failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method != http.MethodGet {
		writeGatewayJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var id, name, slug, plan, status string
	var maxUsers int
	var createdAt time.Time
	err = conn.QueryRow(r.Context(),
		`SELECT id::text, name, slug, plan, status, max_users, created_at FROM tenants WHERE id::text = $1 OR slug = $1`,
		tenantIDStr).Scan(&id, &name, &slug, &plan, &status, &maxUsers, &createdAt)
	if err != nil {
		// (#8) Distinguish not-found from real DB errors; never mask the latter as 404.
		if errors.Is(err, pgx.ErrNoRows) {
			writeGatewayJSONError(w, r, http.StatusNotFound, "tenant not found")
		} else {
			slog.Error("tenant detail: query failed", "error", err)
			writeGatewayJSONError(w, r, http.StatusInternalServerError, "tenant lookup failed")
		}
		return
	}

	// Aggregate usage (#8: log scan failures instead of silently rendering 0)
	var userCount, sessionCount int
	// (#467 R261) a discarded parse error silently rendered zero counts
	// for malformed ids - fail loud instead.
	tenantUUID, err := uuid.Parse(id)
	if err != nil {
		middleware.WriteError(w, r, http.StatusBadRequest, "invalid_argument", "invalid tenant id")
		return
	}
	// (#479(C) R270) two serial count round-trips merged into one
	// (scalar subqueries; independent metrics, same tenant filter).
	if err := conn.QueryRow(r.Context(), `
		SELECT (SELECT count(*) FROM users WHERE tenant_id = $1 AND deleted_at IS NULL),
		       (SELECT count(*) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.tenant_id = $1 AND s.revoked_at IS NULL)
	`, tenantUUID).Scan(&userCount, &sessionCount); err != nil {
		slog.Warn("tenant detail: count query failed", "error", err)
	}

	writeGatewayJSON(w, http.StatusOK, map[string]any{
		"id":         id,
		"name":       name,
		"slug":       slug,
		"plan":       plan,
		"status":     status,
		"max_users":  maxUsers,
		"created_at": createdAt.Format(time.RFC3339),
		"usage": map[string]any{
			"users":           userCount,
			"active_sessions": sessionCount,
		},
	})
}

// --- Health Summary ---

// handleSystemHealth returns comprehensive system health.
// GET /api/v1/system/health
func (gw *Gateway) handleSystemHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	// Collect service health.
	services := []map[string]any{
		{"name": "gateway", "status": "healthy", "url": "self"},
	}

	allHealthy := true
	if gw.healthChecker != nil {
		status := gw.healthChecker.CheckAll(r.Context())
		for _, svc := range status.Services {
			if svc.Status != "healthy" {
				allHealthy = false
			}
			// (#860 R61) include the checker's Error field so the failure
			// cause reaches the operator, not just the name/status pair.
			entry := map[string]any{
				"name":   svc.Name,
				"status": svc.Status,
			}
			if svc.Error != "" {
				entry["error"] = svc.Error
			}
			services = append(services, entry)
		}
	}

	// (#860 R61) infrastructure (database/redis/nats) is NOT probed by the
	// health checker (it covers route backends' /readyz only) - the old
	// hardcoded "connected" kept the dashboard green during real outages.
	// Honest report: unknown, and the top-level status reflects the
	// backends that ARE probed.
	infra := map[string]any{
		"database": map[string]any{"status": "unknown", "type": "postgresql", "note": "not probed by gateway health checker"},
		"redis":    map[string]any{"status": "unknown", "note": "not probed by gateway health checker"},
		"nats":     map[string]any{"status": "unknown", "note": "not probed by gateway health checker"},
	}

	overall := "healthy"
	if !allHealthy {
		overall = "degraded"
	}
	writeGatewayJSON(w, http.StatusOK, map[string]any{
		"status":         overall,
		"version":        "v1.0-beta",
		"timestamp":      time.Now().UTC().Format(time.RFC3339),
		"services":       services,
		"infrastructure": infra,
	})
}

// --- Helpers ---

func writeGatewayJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

// writeGatewayJSONError writes an error in the standard API format
// {"error": {"code": "...", "message": "..."}} matching backend services.
func writeGatewayJSONError(w http.ResponseWriter, r *http.Request, statusCode int, message string) {
	// (sa-135 residual, landed R57) codes aligned with the pkg/errors
	// vocabulary (429=resource_exhausted, 500=internal) - the previous
	// rate_limit_exceeded/internal_error set diverged from every backend
	// service while this comment claimed to match them.
	code := "internal"
	switch statusCode {
	case http.StatusBadRequest:
		code = "invalid_argument"
	case http.StatusUnauthorized:
		code = "unauthenticated"
	case http.StatusForbidden:
		code = "permission_denied"
	case http.StatusNotFound:
		code = "not_found"
	case http.StatusConflict:
		code = "already_exists"
	case http.StatusTooManyRequests:
		code = "resource_exhausted"
	case http.StatusMethodNotAllowed:
		code = "method_not_allowed"
	}
	// (#460 R256 leg5) delegate to the WriteError family: identical nested
	// shape plus request_id envelope field + X-Request-ID header for all
	// 54 callers (sa-160 census; zero rigid test pins).
	middleware.WriteError(w, r, statusCode, code, message)
}
