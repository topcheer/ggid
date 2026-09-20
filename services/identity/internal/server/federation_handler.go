package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handleFederation routes Federation Hub endpoints.
func (h *HTTPHandler) handleFederation(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/federation/entities"):
		h.fedEntities(w, r)
	case strings.HasSuffix(path, "/federation/transform-rules"):
		h.fedTransformRules(w, r)
	case strings.HasSuffix(path, "/federation-configuration"):
		h.fedDiscovery(w, r)
	case strings.HasSuffix(path, "/federation/route-email"):
		h.fedRouteEmail(w, r)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (h *HTTPHandler) fedEntities(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	// (#113 R48) SECURITY: federation trust (entity trust-level/direction,
	// enable/disable) is an org-level security control - mutation is
	// admin-only (same family as the R44-R46 gates), and the tenant MUST
	// come from verified context (nil tc previously fell through with the
	// body's tenant_id trusted).
	if r.Method != http.MethodGet {
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		if tc == nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
	}
	switch r.Method {
	case http.MethodPost:
		var e FederationEntity
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		e.TenantID = tc.TenantID
		if e.EntityID == "" || e.EntityName == "" {
			writeJSONError(w, http.StatusBadRequest, "entity_id and entity_name required")
			return
		}
		// (#432 R223) #431-family: federation_entities columns are TEXT -
		// cap the attacker-controlled strings (1MB body reader is not a field
		// contract).
		if len(e.EntityName) > 128 || len(e.EntityID) > 512 {
			writeJSONError(w, http.StatusBadRequest, "entity_name exceeds 128 or entity_id exceeds 512 characters")
			return
		}
		if len(e.MetadataURL) > 2048 || len(e.Issuer) > 2048 {
			writeJSONError(w, http.StatusBadRequest, "metadata_url/issuer exceed 2048 characters")
			return
		}
		// (#432 sa-62) jwks_url also flows from the request body into the
		// INSERT (the "server-populated at discovery" assumption only holds
		// for the refresh path) - cap it like its URL siblings.
		if len(e.JWKSURL) > 2048 {
			writeJSONError(w, http.StatusBadRequest, "jwks_url exceeds 2048 characters")
			return
		}
		if e.TrustLevel == "" {
			e.TrustLevel = "pending"
		}
		if e.TrustDirection == "" {
			e.TrustDirection = "inbound"
		}
		// (#438 R227) enum-ish TEXT columns that slipped the #432 cap list:
		// uncapped they allowed ~1MB junk per column. Defaults are the
		// codebase's only producers - whitelist and reject unknowns.
		enumOK := func(v string, allowed ...string) bool {
			for _, a := range allowed {
				if v == a {
					return true
				}
			}
			return false
		}
		if !enumOK(e.EntityType, "sp", "idp") {
			writeJSONError(w, http.StatusBadRequest, "entity_type must be one of: sp, idp")
			return
		}
		if !enumOK(e.Protocol, "saml", "oidc") {
			writeJSONError(w, http.StatusBadRequest, "protocol must be one of: saml, oidc")
			return
		}
		if !enumOK(e.TrustLevel, "pending", "verified") {
			writeJSONError(w, http.StatusBadRequest, "trust_level must be one of: pending, verified")
			return
		}
		if !enumOK(e.TrustDirection, "inbound", "outbound") {
			writeJSONError(w, http.StatusBadRequest, "trust_direction must be one of: inbound, outbound")
			return
		}
		e.Enabled = true
		if h.fedRepo != nil {
			if err := h.fedRepo.CreateEntity(r.Context(), &e); err != nil {
				slog.Error("federation entity create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		writeJSON(w, http.StatusCreated, e)
	case http.MethodGet:
		var entities []*FederationEntity
		if h.fedRepo != nil && tc != nil {
			var err error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
			entities, err = h.fedRepo.ListEntities(r.Context(), tc.TenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to load federation entities")
				return
			}
		}
		if entities == nil {
			entities = []*FederationEntity{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"entities": entities, "total": len(entities)})
	case http.MethodDelete:
		idStr := r.URL.Query().Get("id")
		if id, err := uuid.Parse(idStr); err == nil && h.fedRepo != nil && tc != nil {
			// (#R199 V1, sa-174) the repo error was discarded outright and a
			// 204 was written unconditionally - a failed delete masqueraded
			// as success.
			if err := h.fedRepo.DeleteEntity(r.Context(), id, tc.TenantID); err != nil {
				slog.Error("federation entity delete failed", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *HTTPHandler) fedTransformRules(w http.ResponseWriter, r *http.Request) {
	tc, _ := ggidtenant.FromContext(r.Context())
	// (#113 R48) SECURITY: transform rules rewrite inbound federated
	// attributes - mutation is admin-only and tenant comes from verified
	// context (nil tc previously fell through with the body tenant).
	if r.Method != http.MethodGet {
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		if tc == nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
	}
	switch r.Method {
	case http.MethodPost:
		var t TransformRule
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid body")
			return
		}
		t.TenantID = tc.TenantID
		t.Enabled = true
		// (#432 R223) assertion_transform_rules.name is TEXT - cap it.
		if len(t.Name) > 128 {
			writeJSONError(w, http.StatusBadRequest, "name exceeds 128 characters")
			return
		}
		// (#438 R227 sa-74) the transform INSERT's enum-ish columns missed the
		// family sweep: source/target_protocol mirror the entity whitelist;
		// transform_type has no canonical domain anywhere (zero producers)
		// so it gets a tight cap instead of an invented whitelist.
		enumOKT := func(v string, allowed ...string) bool {
			for _, a := range allowed {
				if v == a {
					return true
				}
			}
			return false
		}
		if !enumOKT(t.SourceProtocol, "saml", "oidc") || !enumOKT(t.TargetProtocol, "saml", "oidc") {
			writeJSONError(w, http.StatusBadRequest, "source/target_protocol must be one of: saml, oidc")
			return
		}
		if len(t.TransformType) > 64 {
			writeJSONError(w, http.StatusBadRequest, "transform_type exceeds 64 characters")
			return
		}
		if h.fedRepo != nil {
			if err := h.fedRepo.CreateTransformRule(r.Context(), &t); err != nil {
				// (#113 R48) error no longer swallowed into a fabricated 201.
				slog.Error("federation transform rule create failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
				writeJSONError(w, http.StatusInternalServerError, "failed")
				return
			}
		}
		writeJSON(w, http.StatusCreated, t)
	case http.MethodGet:
		var rules []*TransformRule
		if h.fedRepo != nil && tc != nil {
			var err error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
			rules, err = h.fedRepo.ListTransformRules(r.Context(), tc.TenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to load transform rules")
				return
			}
		}
		if rules == nil {
			rules = []*TransformRule{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "total": len(rules)})
	}
}

func (h *HTTPHandler) fedDiscovery(w http.ResponseWriter, r *http.Request) {
	// Unified federation discovery endpoint.
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":            "ggid",
		"protocols":         []string{"saml", "oidc", "ldap", "did", "scim"},
		"trust_framework":   "centralized",
		"entity_types":      []string{"idp", "sp", "both"},
		"cert_validation":   "fingerprint",
		"transform_support": true,
	})
}

func (h *HTTPHandler) fedRouteEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Email == "" || !strings.Contains(req.Email, "@") {
		writeJSONError(w, http.StatusBadRequest, "valid email required")
		return
	}
	domain := strings.SplitN(req.Email, "@", 2)[1]
	tc, _ := ggidtenant.FromContext(r.Context())
	var entityID string
	if h.fedRepo != nil && tc != nil {
		entityID, _ = h.fedRepo.RouteEmailDomain(r.Context(), tc.TenantID, domain)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email":     req.Email,
		"domain":    domain,
		"entity_id": entityID,
		"routed":    entityID != "",
	})
}

// SetFedRepo injects the federation repository.
func (h *HTTPHandler) SetFedRepo(repo *federationRepo) {
	h.fedRepo = repo
}
