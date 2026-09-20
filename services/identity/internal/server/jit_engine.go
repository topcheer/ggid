package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/pii"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var jitHTTPClient = &http.Client{Timeout: 10 * time.Second} // (#603 R35) package-level: was rebuilt per JIT provision call (jml_engine.go:59 reuse pattern)

// JITMapping defines how external IdP attributes map to GGID users + roles.
type JITMapping struct {
	ID            uuid.UUID      `json:"id"`
	TenantID      uuid.UUID      `json:"tenant_id"`
	Protocol      string         `json:"protocol"` // saml, oidc, ldap, scim
	IdpEntityID   string         `json:"idp_entity_id"`
	AttributeMap  map[string]any `json:"attribute_map"` // source_attr → GGID field
	GroupMap      map[string]any `json:"group_map"`     // external_group → GGID role_id
	DefaultRoleID string         `json:"default_role_id,omitempty"`
	Enabled       bool           `json:"enabled"`
	CreatedAt     time.Time      `json:"created_at"`
}

// JITResult is the outcome of a JIT provisioning pipeline run.
type JITResult struct {
	Action        string   `json:"action"` // created, updated, no_change, error
	UserID        string   `json:"user_id,omitempty"`
	Username      string   `json:"username,omitempty"`
	AssignedRoles []string `json:"assigned_roles,omitempty"`
	DryRun        bool     `json:"dry_run"`
	Log           []string `json:"log,omitempty"`
}

// jitRepo manages JIT mappings.
type jitRepo struct {
	pool *pgxpool.Pool
}

func newJITRepo(pool *pgxpool.Pool) *jitRepo {
	return &jitRepo{pool: pool}
}

func (r *jitRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS jit_mappings (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL,
			protocol TEXT NOT NULL,
			idp_entity_id TEXT NOT NULL,
			attribute_map JSONB NOT NULL DEFAULT '{}',
			group_map JSONB NOT NULL DEFAULT '{}',
			default_role_id TEXT,
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			UNIQUE(tenant_id, protocol, idp_entity_id)
		);
		CREATE INDEX IF NOT EXISTS idx_jit_mappings ON jit_mappings(tenant_id, protocol, enabled);
	`)
	return err
}

func (r *jitRepo) Create(ctx context.Context, m *JITMapping) error {
	if r.pool == nil {
		return nil
	}
	if m.ID == uuid.Nil {
		m.ID = uuid.New()
	}
	attrJSON, _ := json.Marshal(m.AttributeMap)
	groupJSON, _ := json.Marshal(m.GroupMap)
	_, err := r.pool.Exec(ctx,
		`INSERT INTO jit_mappings (id,tenant_id,protocol,idp_entity_id,attribute_map,group_map,default_role_id,enabled) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		m.ID, m.TenantID, m.Protocol, m.IdpEntityID, attrJSON, groupJSON, m.DefaultRoleID, m.Enabled)
	return err
}

func (r *jitRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*JITMapping, error) {
	if r.pool == nil {
		return []*JITMapping{}, nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id,protocol,idp_entity_id,attribute_map,group_map,COALESCE(default_role_id,''),enabled,created_at FROM jit_mappings WHERE tenant_id=$1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*JITMapping
	for rows.Next() {
		var m JITMapping
		var attrJSON, groupJSON []byte
		if err := rows.Scan(&m.ID, &m.Protocol, &m.IdpEntityID, &attrJSON, &groupJSON, &m.DefaultRoleID, &m.Enabled, &m.CreatedAt); err != nil {
			continue
		}
		json.Unmarshal(attrJSON, &m.AttributeMap)
		json.Unmarshal(groupJSON, &m.GroupMap)
		result = append(result, &m)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *jitRepo) Find(ctx context.Context, tenantID uuid.UUID, protocol, idpEntityID string) (*JITMapping, error) {
	if r.pool == nil {
		return nil, fmt.Errorf("not found")
	}
	row := r.pool.QueryRow(ctx,
		`SELECT id,protocol,idp_entity_id,attribute_map,group_map,COALESCE(default_role_id,''),enabled,created_at FROM jit_mappings WHERE tenant_id=$1 AND protocol=$2 AND idp_entity_id=$3 AND enabled=TRUE`,
		tenantID, protocol, idpEntityID)
	var m JITMapping
	var attrJSON, groupJSON []byte
	if err := row.Scan(&m.ID, &m.Protocol, &m.IdpEntityID, &attrJSON, &groupJSON, &m.DefaultRoleID, &m.Enabled, &m.CreatedAt); err != nil {
		return nil, fmt.Errorf("not found")
	}
	json.Unmarshal(attrJSON, &m.AttributeMap)
	json.Unmarshal(groupJSON, &m.GroupMap)
	return &m, nil
}

// --- JIT Pipeline: extract → resolve → create/update → map → audit ---

// RunJITPipeline processes an IdP assertion through the JIT mapping pipeline.
// This is the standalone version (used by tests, no user creation).
func RunJITPipeline(mapping *JITMapping, externalAttrs map[string]any, dryRun bool) *JITResult {
	return runJITPipelineInternal(nil, mapping, externalAttrs, dryRun)
}

// RunJITPipelineWithHandler processes JIT with real user provisioning via HTTP.
func (h *HTTPHandler) RunJITPipelineWithHandler(mapping *JITMapping, externalAttrs map[string]any, dryRun bool) *JITResult {
	return runJITPipelineInternal(h, mapping, externalAttrs, dryRun)
}

func runJITPipelineInternal(h *HTTPHandler, mapping *JITMapping, externalAttrs map[string]any, dryRun bool) *JITResult {
	result := &JITResult{DryRun: dryRun, Log: []string{}}

	// 1. Extract: map external attributes to GGID user fields using attribute_map.
	resolved := make(map[string]any)
	for ggidField, sourceSpec := range mapping.AttributeMap {
		sourceKey, _ := sourceSpec.(string)
		if sourceKey == "" {
			continue
		}
		if val, ok := externalAttrs[sourceKey]; ok {
			resolved[ggidField] = val
		}
	}
	result.Log = append(result.Log, fmt.Sprintf("extracted %d attributes from %d source attrs", len(resolved), len(externalAttrs)))

	// 2. Resolve: determine username/email.
	username, _ := resolved["username"].(string)
	email, _ := resolved["email"].(string)
	if email == "" {
		email, _ = externalAttrs["email"].(string)
	}
	if username == "" {
		username = email
	}
	result.Username = username
	result.Log = append(result.Log, fmt.Sprintf("resolved username=%s email=%s", username, email))

	// 3. Create/Update: in production, query/create user in DB.
	if email == "" {
		result.Action = "error"
		result.Log = append(result.Log, "no email found — cannot provision user")
		return result
	}

	// 4. Map groups → roles.
	var assignedRoles []string
	for ggidRole, sourceGroupSpec := range mapping.GroupMap {
		sourceGroup, _ := sourceGroupSpec.(string)
		if sourceGroup == "" {
			continue
		}
		// Check if user's external groups contain this group.
		if groups, ok := externalAttrs["groups"].([]any); ok {
			for _, g := range groups {
				if fmt.Sprintf("%v", g) == sourceGroup {
					assignedRoles = append(assignedRoles, ggidRole)
					break
				}
			}
		}
	}
	// Apply default role if no group matched.
	if len(assignedRoles) == 0 && mapping.DefaultRoleID != "" {
		assignedRoles = append(assignedRoles, mapping.DefaultRoleID)
	}
	result.AssignedRoles = assignedRoles
	result.Log = append(result.Log, fmt.Sprintf("mapped %d roles from groups", len(assignedRoles)))

	// 5. Determine action.
	if dryRun {
		result.Action = "no_change"
		result.Log = append(result.Log, "dry-run: would create/update user")
	} else if h != nil {
		// Create or update user via identity service internal API.
		userID, action := h.provisionUserViaHTTP(mapping.TenantID, email, username, resolved)
		result.UserID = userID
		result.Action = action
		result.Log = append(result.Log, fmt.Sprintf("user %s %s with %d roles", result.UserID, action, len(assignedRoles)))
		slog.Info("JIT provisioned user", "user_id", result.UserID, "email", pii.MaskEmail(email), "roles", assignedRoles, "protocol", mapping.Protocol, "action", action)
	} else {
		// Standalone mode (no handler) — simulate creation.
		result.UserID = uuid.New().String()
		result.Action = "created"
		result.Log = append(result.Log, fmt.Sprintf("user %s created (standalone) with %d roles", result.UserID, len(assignedRoles)))
	}

	return result
}

// --- API Handlers ---

func (h *HTTPHandler) handleJIT(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// (#104 R45) SECURITY: the whole /jit/ family was reachable with no
	// in-service authz - InternalAuthPathOnly only gates /internal/ paths,
	// so any caller reaching the identity port could create mappings (and
	// dry-run the role pipeline). Admin scope required (tenant:admin
	// manages its own tenant's mappings; platform:admin for the rest).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	if strings.HasSuffix(path, "/dry-run") {
		h.jitDryRun(w, r)
		return
	}

	switch r.Method {
	case http.MethodPost:
		h.jitCreateMapping(w, r)
	case http.MethodGet:
		h.jitListMappings(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) jitCreateMapping(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	var m JITMapping
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	// (#104 R45) Never persist a client-supplied or zero tenant - a missing
	// tenant context previously stored uuid.Nil mappings.
	if tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	m.TenantID = tc.TenantID
	if m.Protocol == "" || m.IdpEntityID == "" {
		writeJSONError(w, http.StatusBadRequest, "protocol and idp_entity_id required")
		return
	}
	// (#104 R45) protocol is a closed enum (see struct comment).
	switch m.Protocol {
	case "saml", "oidc", "ldap", "scim":
	default:
		writeJSONError(w, http.StatusBadRequest, "protocol must be one of saml, oidc, ldap, scim")
		return
	}
	// (#104 R45) group_map keys and default_role_id are GGID role IDs -
	// they flow verbatim into AssignedRoles, so they must be well-formed
	// UUIDs (existence/tenant-scope check is a follow-up once the pipeline
	// has a live consumer).
	for k := range m.GroupMap {
		if _, err := uuid.Parse(k); err != nil {
			writeJSONError(w, http.StatusBadRequest, "group_map keys must be GGID role UUIDs")
			return
		}
	}
	if m.DefaultRoleID != "" {
		if _, err := uuid.Parse(m.DefaultRoleID); err != nil {
			writeJSONError(w, http.StatusBadRequest, "default_role_id must be a GGID role UUID")
			return
		}
	}
	m.Enabled = true
	if h.jitRepo != nil {
		if err := h.jitRepo.Create(r.Context(), &m); err != nil {
			slog.Error("jit mapping create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
			writeJSONError(w, http.StatusInternalServerError, "failed")
			return
		}
	}
	writeJSON(w, http.StatusCreated, m)
}

func (h *HTTPHandler) jitListMappings(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	var mappings []*JITMapping
	if h.jitRepo != nil && tc != nil {
		var err error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
		mappings, err = h.jitRepo.List(r.Context(), tc.TenantID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to load JIT mappings")
			return
		}
	}
	if mappings == nil {
		mappings = []*JITMapping{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": mappings, "total": len(mappings)})
}

func (h *HTTPHandler) jitDryRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Protocol      string         `json:"protocol"`
		IdpEntityID   string         `json:"idp_entity_id"`
		ExternalAttrs map[string]any `json:"external_attributes"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	tc, _ := ggidtenant.FromContext(r.Context())

	// Find mapping.
	var mapping *JITMapping
	if h.jitRepo != nil && tc != nil {
		var ferr error // (#956 R58) infra error must not masquerade as 404 (#949 canon)
		mapping, ferr = h.jitRepo.Find(r.Context(), tc.TenantID, req.Protocol, req.IdpEntityID)
		if ferr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to load JIT mapping")
			return
		}
	}
	if mapping == nil {
		writeJSONError(w, http.StatusNotFound, "no JIT mapping found for protocol/entity")
		return
	}

	result := RunJITPipeline(mapping, req.ExternalAttrs, true)
	writeJSON(w, http.StatusOK, result)
}

// SetJITRepo injects the JIT mapping repository.
func (h *HTTPHandler) SetJITRepo(repo *jitRepo) {
	h.jitRepo = repo
}

// provisionUserViaHTTP creates or updates a user via the identity service internal API.
// Returns (userID, action) where action is "created" or "updated".
func (h *HTTPHandler) provisionUserViaHTTP(tenantID uuid.UUID, email, username string, attrs map[string]any) (string, string) {
	identityURL := os.Getenv("IDENTITY_SERVICE_URL")
	if identityURL == "" {
		identityURL = "http://localhost:8081"
	}

	body, _ := json.Marshal(map[string]any{
		"email":    email,
		"username": username,
		"status":   "active",
	})

	// Check if user exists first (GET by email).
	checkResp, err := jitHTTPClient.Get(identityURL + "/api/v1/users?email=" + url.QueryEscape(email))
	if err == nil && checkResp != nil {
		defer checkResp.Body.Close()
		if checkResp.StatusCode == http.StatusOK {
			// User exists → PUT update.
			var existing struct {
				ID string `json:"id"`
			}
			if json.NewDecoder(checkResp.Body).Decode(&existing) == nil && existing.ID != "" {
				req, _ := http.NewRequest(http.MethodPut, identityURL+"/api/v1/users/"+existing.ID, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := jitHTTPClient.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				return existing.ID, "updated"
			}
		}
	}

	// User doesn't exist → POST create.
	resp, err := jitHTTPClient.Post(identityURL+"/api/v1/users", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", "error"
	}
	defer resp.Body.Close()

	var result struct {
		ID string `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&result)

	if result.ID != "" {
		return result.ID, "created"
	}
	return "", "error"
}
