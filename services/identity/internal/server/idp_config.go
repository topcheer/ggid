package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/idpconfig"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// keepSecretSentinel may be sent in place of a secret on PUT to retain the
// stored value without the console ever needing to echo it back.
const keepSecretSentinel = "__GGID_KEEP__"

// idpConfigResponse is the API view of a tenant IdP config. Secrets are never
// echoed: sealed fields are replaced by has_<field> booleans.
type idpConfigResponse struct {
	ID            string            `json:"id"`
	TenantID      string            `json:"tenant_id"`
	IdPType       idpconfig.IdPType `json:"idp_type"`
	Name          string            `json:"name"`
	Enabled       bool              `json:"enabled"`
	ConfigJSON    json.RawMessage   `json:"config_json"`
	HasSecrets    bool              `json:"has_secrets"`
	SecretsStored []string          `json:"secrets_stored,omitempty"`
	CreatedAt     string            `json:"created_at,omitempty"`
	UpdatedAt     string            `json:"updated_at,omitempty"`
}

// idpConfigUpsertRequest is the create/update body. idp_type is immutable
// after creation (it selects the protocol the auth service speaks).
type idpConfigUpsertRequest struct {
	IdPType    string          `json:"idp_type"`
	Name       string          `json:"name"`
	ConfigJSON json.RawMessage `json:"config_json"`
	Enabled    *bool           `json:"enabled"`
}

// handleIdPConfig handles CRUD for per-tenant IdP configurations.
//
// Routes (dispatched from handleBranding):
//
//	GET    /api/v1/tenants/{id}/idp-config            — list configs
//	POST   /api/v1/tenants/{id}/idp-config            — create config
//	GET    /api/v1/tenants/{id}/idp-config/{configId} — get config
//	PUT    /api/v1/tenants/{id}/idp-config/{configId} — update config
//	DELETE /api/v1/tenants/{id}/idp-config/{configId} — delete config
//
// Authorization: tenant:admin (or platform:admin, which may target any
// tenant). Secrets inside config_json are encrypted at rest by the store and
// are never returned to the caller.
func (h *HTTPHandler) handleIdPConfig(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	// parts: ["api", "v1", "tenants", "{tenantID}", "idp-config", ...]

	if len(parts) < 5 || parts[4] != "idp-config" {
		writeJSONError(w, http.StatusBadRequest, "invalid idp-config path")
		return
	}

	tenantID, err := uuid.Parse(parts[3])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}

	// SECURITY: admin scope for every method — IdP configs hold OAuth client
	// secrets / SAML keys; a plain relay-authenticated user must not read them.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// SECURITY: fail-closed tenant check. Context first, then X-Tenant-ID
	// (set by the gateway from the verified JWT). A caller may only address
	// its own tenant unless it holds platform:admin.
	ctx, tc, ok := resolveIdPTenantContext(r)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if tc.TenantID != tenantID {
		if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "cannot access another tenant's IdP config")
			return
		}
		// Platform admin acts on behalf of the target tenant: rebind the
		// tenant context so the service-level ownership check (which is
		// deliberately independent of HTTP headers) accepts the access.
		target := *tc
		target.TenantID = tenantID
		ctx = ggidtenant.WithContext(r.Context(), &target)
	}

	// Check for configId in path (single-resource operations).
	var configID *uuid.UUID
	if len(parts) >= 6 && parts[5] != "" {
		id, err := uuid.Parse(parts[5])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid config id")
			return
		}
		configID = &id
	}

	switch {
	case r.Method == http.MethodGet && configID == nil:
		h.listIdPConfigs(w, r, ctx, tenantID)
	case r.Method == http.MethodPost && configID == nil:
		h.createIdPConfig(w, r, ctx, tenantID)
	case r.Method == http.MethodGet && configID != nil:
		h.getIdPConfig(w, ctx, *configID)
	case r.Method == http.MethodPut && configID != nil:
		h.updateIdPConfig(w, r, ctx, *configID)
	case r.Method == http.MethodDelete && configID != nil:
		h.deleteIdPConfig(w, ctx, *configID)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// resolveIdPTenantContext returns the request context carrying the caller's
// tenant (from the gateway context or the X-Tenant-ID header).
func resolveIdPTenantContext(r *http.Request) (context.Context, *ggidtenant.Context, bool) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil || tc == nil || tc.TenantID == uuid.Nil {
		headerTID := r.Header.Get("X-Tenant-ID")
		if headerTID == "" {
			return nil, nil, false
		}
		parsed, perr := uuid.Parse(headerTID)
		if perr != nil {
			return nil, nil, false
		}
		tc = &ggidtenant.Context{TenantID: parsed}
	}
	return ggidtenant.WithContext(r.Context(), tc), tc, true
}

// newIdPConfigStore selects the IdP config persistence: the encrypted
// Postgres store when a pool is configured, otherwise an in-memory store
// (unit tests / dev without a database). Secret sealing happens inside the PG
// store, so secrets never reach the database in plaintext.
func newIdPConfigStore(pool *pgxpool.Pool) idpconfig.Store {
	if pool == nil {
		return idpconfig.NewMemoryStore()
	}
	return idpconfig.NewPGStore(pool)
}

func (h *HTTPHandler) listIdPConfigs(w http.ResponseWriter, r *http.Request, ctx context.Context, tenantID uuid.UUID) {
	configs, err := h.idpConfigSvc.List(ctx, tenantID)
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	resp := make([]idpConfigResponse, 0, len(configs))
	for _, cfg := range configs {
		resp = append(resp, toIdPConfigResponse(cfg))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configs": resp,
		"count":   len(resp),
	})
}

func (h *HTTPHandler) createIdPConfig(w http.ResponseWriter, r *http.Request, ctx context.Context, tenantID uuid.UUID) {
	req, ok := decodeIdPUpsertRequest(w, r, true)
	if !ok {
		return
	}
	cfg, err := h.idpConfigSvc.Create(ctx, tenantID, idpconfig.IdPType(req.IdPType), req.Name, string(req.ConfigJSON))
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	if req.Enabled != nil && !*req.Enabled {
		cfg, err = h.idpConfigSvc.Update(ctx, cfg.ID, cfg.Name, cfg.ConfigJSON, false)
		if err != nil {
			writeIdPStoreError(w, err)
			return
		}
	}
	slog.InfoContext(ctx, "idp config created",
		"config_id", cfg.ID, "tenant_id", tenantID, "idp_type", cfg.IdPType, "name", cfg.Name)
	writeJSON(w, http.StatusCreated, toIdPConfigResponse(cfg))
}

func (h *HTTPHandler) getIdPConfig(w http.ResponseWriter, ctx context.Context, id uuid.UUID) {
	cfg, err := h.idpConfigSvc.Get(ctx, id)
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toIdPConfigResponse(cfg))
}

func (h *HTTPHandler) updateIdPConfig(w http.ResponseWriter, r *http.Request, ctx context.Context, id uuid.UUID) {
	req, ok := decodeIdPUpsertRequest(w, r, false)
	if !ok {
		return
	}
	existing, err := h.idpConfigSvc.Get(ctx, id)
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	if req.IdPType != "" && req.IdPType != string(existing.IdPType) {
		writeJSONError(w, http.StatusBadRequest, "idp_type is immutable; delete and recreate the config")
		return
	}
	configJSON := existing.ConfigJSON // unchanged when the request omits config_json
	if len(req.ConfigJSON) > 0 {
		var err error
		configJSON, err = mergeKeepSecretSentinel(existing.ConfigJSON, string(req.ConfigJSON))
		if err != nil {
			writeIdPStoreError(w, err)
			return
		}
	}
	name := req.Name
	if strings.TrimSpace(name) == "" {
		name = existing.Name
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	cfg, err := h.idpConfigSvc.Update(ctx, id, name, configJSON, enabled)
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	slog.InfoContext(ctx, "idp config updated", "config_id", id, "tenant_id", cfg.TenantID, "name", cfg.Name, "enabled", enabled)
	writeJSON(w, http.StatusOK, toIdPConfigResponse(cfg))
}

func (h *HTTPHandler) deleteIdPConfig(w http.ResponseWriter, ctx context.Context, id uuid.UUID) {
	cfg, err := h.idpConfigSvc.Get(ctx, id)
	if err != nil {
		writeIdPStoreError(w, err)
		return
	}
	if err := h.idpConfigSvc.Delete(ctx, id); err != nil {
		writeIdPStoreError(w, err)
		return
	}
	slog.InfoContext(ctx, "idp config deleted", "config_id", id, "tenant_id", cfg.TenantID, "name", cfg.Name)
	w.WriteHeader(http.StatusNoContent)
}

// decodeIdPUpsertRequest parses and validates the request body. config_json
// must be a JSON object (it is stored as JSONB and consumed as a map).
func decodeIdPUpsertRequest(w http.ResponseWriter, r *http.Request, requireType bool) (idpConfigUpsertRequest, bool) {
	var req idpConfigUpsertRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return req, false
	}
	req.IdPType = strings.ToLower(strings.TrimSpace(req.IdPType))
	req.Name = strings.TrimSpace(req.Name)
	if requireType && req.IdPType == "" {
		req.IdPType = string(idpconfig.IdPTypeOIDC)
	}
	if req.IdPType != "" {
		switch idpconfig.IdPType(req.IdPType) {
		case idpconfig.IdPTypeOIDC, idpconfig.IdPTypeSAML, idpconfig.IdPTypeLDAP:
		default:
			writeJSONError(w, http.StatusBadRequest, "idp_type must be one of: oidc, saml, ldap")
			return req, false
		}
	}
	if requireType && req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return req, false
	}
	if len(req.Name) > 100 {
		writeJSONError(w, http.StatusBadRequest, "name must be at most 100 characters")
		return req, false
	}
	if len(req.ConfigJSON) == 0 {
		if requireType {
			writeJSONError(w, http.StatusBadRequest, "config_json must be a JSON object")
			return req, false
		}
		// Update without config_json: keep the stored config (e.g. pure rename).
		return req, true
	}
	if !isJSONObject(string(req.ConfigJSON)) {
		writeJSONError(w, http.StatusBadRequest, "config_json must be a JSON object")
		return req, false
	}
	return req, true
}

func isJSONObject(s string) bool {
	var m map[string]any
	return json.Unmarshal([]byte(s), &m) == nil && m != nil
}

// toIdPConfigResponse masks sealed secrets: each encrypted field is replaced by
// a boolean so the UI can show "configured" without ever receiving the value.
func toIdPConfigResponse(cfg *idpconfig.TenantIdPConfig) idpConfigResponse {
	masked, stored, err := idpconfig.MaskSecrets(cfg.ConfigJSON)
	if err != nil {
		// Never fail a read because of a legacy value; show no secret fields.
		masked, stored = cfg.ConfigJSON, nil
	}
	resp := idpConfigResponse{
		ID:            cfg.ID.String(),
		TenantID:      cfg.TenantID.String(),
		IdPType:       cfg.IdPType,
		Name:          cfg.Name,
		Enabled:       cfg.Enabled,
		ConfigJSON:    json.RawMessage(masked),
		HasSecrets:    len(stored) > 0,
		SecretsStored: stored,
	}
	if !cfg.CreatedAt.IsZero() {
		resp.CreatedAt = cfg.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !cfg.UpdatedAt.IsZero() {
		resp.UpdatedAt = cfg.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return resp
}

// mergeKeepSecretSentinel replaces keepSecretSentinel values in the incoming
// config_json with the currently stored (sealed) values, so an update can keep
// secrets the console never saw.
func mergeKeepSecretSentinel(storedJSON, incomingJSON string) (string, error) {
	if !strings.Contains(incomingJSON, keepSecretSentinel) {
		return incomingJSON, nil
	}
	stored, ok := parseJSONObject(storedJSON)
	if !ok {
		return "", errors.New("stored config is not a JSON object")
	}
	incoming, ok := parseJSONObject(incomingJSON)
	if !ok {
		return "", errors.New("config_json must be a JSON object")
	}
	for k, v := range incoming {
		if s, ok := v.(string); ok && s == keepSecretSentinel {
			if sv, ok := stored[k]; ok {
				incoming[k] = sv
			} else {
				delete(incoming, k)
			}
		}
	}
	out, err := json.Marshal(incoming)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func parseJSONObject(s string) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// writeIdPStoreError maps service/store errors to HTTP status codes. Internal
// errors (SQL failures, etc.) are logged and answered with a generic 500 so no
// backend detail reaches the client.
func writeIdPStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, idpconfig.ErrValidation):
		writeJSONError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), idpconfig.ErrValidation.Error()+": "))
	case errors.Is(err, idpconfig.ErrTenantContext):
		writeJSONError(w, http.StatusForbidden, "tenant context required")
	case errors.Is(err, idpconfig.ErrNotFound), errors.Is(err, idpconfig.ErrForbidden):
		// Foreign-tenant resources answer 404 so their existence is not leaked.
		writeJSONError(w, http.StatusNotFound, "IdP config not found")
	case errors.Is(err, idpconfig.ErrDuplicate):
		writeJSONError(w, http.StatusConflict, "an IdP config with this name already exists")
	case errors.Is(err, idpconfig.ErrStoreUnavailable):
		writeJSONError(w, http.StatusServiceUnavailable, "IdP config store unavailable")
	case strings.Contains(err.Error(), "GGID_ENCRYPTION_KEY") || strings.Contains(err.Error(), "seal "):
		writeJSONError(w, http.StatusInternalServerError, "failed to protect IdP secret")
		slog.Error("idp config secret sealing failed", "error", err)
	default:
		slog.Error("idp config store error", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to persist IdP config")
	}
}
