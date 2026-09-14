package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DLPPolicyRule defines a single DLP egress redaction rule.
type DLPPolicyRule struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	FieldType      string `json:"field_type"`     // ssn, credit_card, email, phone, api_key, jwt, password
	Strategy       string `json:"strategy"`       // full_mask, partial_mask, email_mask, tokenize, remove
	Condition      string `json:"condition"`      // e.g. "role!=admin"
	Classification string `json:"classification"` // core, important, general
	Enabled        bool   `json:"enabled"`
	CreatedAt      string `json:"created_at"`
}

// handleDLPoliciesCRUD handles DB-backed DLP policy CRUD.
// Replaces the old hardcoded stub at line 26.
func (h *Handler) handleDLPPoliciesCRUD(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.listDLPPolicies(w, r)
	case http.MethodPost, http.MethodPut, http.MethodDelete:
		// (#390 R196 + #458 R248) DLP rules control PII masking/redaction;
		// these mutations write DURABLE rows (auth_dlp_policies) with NO
		// tenant dimension - a tenant:admin rewriting them mutates the
		// masking policy family-wide (cross-tenant config tampering,
		// #454/#458 family): platform-only. GET is admin-gated now too
		// (see listDLPPolicies) - policy content enumerates the PII
		// masking surface.
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "admin scope required")
			return
		}
		if r.Method == http.MethodPost {
			h.createDLPPolicy(w, r)
		} else if r.Method == http.MethodPut {
			h.updateDLPPolicy(w, r)
		} else {
			h.deleteDLPPolicy(w, r)
		}
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) listDLPPolicies(w http.ResponseWriter, r *http.Request) {
	// (#458 R248) the GET arm had NO gate at all - any authenticated user
	// could enumerate the whole (tenantless) policy family incl. PII field
	// names and mask rules. Admin gate now; store stays platform-owned.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if h.memMapRepo != nil {
		// (#459 R251) bounded read (platform-owned tenantless rows; no
		// tenant predicate available - LIMIT only, matches #458 batch-4).
		policies, err := h.memMapRepo.ListJSONLimit(r.Context(), "auth_dlp_policies", 1000)
		if err != nil {
			// (#655 R52) a DB fault must not masquerade as "zero policies":
			// the admin audits masking coverage through this list.
			writeError(w, http.StatusInternalServerError, "dlp policy store unavailable")
			return
		}
		if policies != nil {
			writeJSON(w, http.StatusOK, map[string]any{"policies": policies, "total": len(policies)})
			return
		}
	}
	// Fallback: return empty list (no hardcoded mock).
	writeJSON(w, http.StatusOK, map[string]any{"policies": []any{}, "total": 0})
}

func (h *Handler) createDLPPolicy(w http.ResponseWriter, r *http.Request) {
	var rule DLPPolicyRule
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if rule.Name == "" || rule.FieldType == "" || rule.Strategy == "" {
		writeError(w, http.StatusBadRequest, "name, field_type, and strategy are required")
		return
	}
	rule.ID = uuid.New().String()
	if rule.CreatedAt == "" {
		rule.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	rule.Enabled = true

	if h.memMapRepo != nil {
		data, _ := json.Marshal(rule)
		var m map[string]any
		json.Unmarshal(data, &m)
		err := h.memMapRepo.StoreJSON(r.Context(), "auth_dlp_policies", rule.ID, m)
		if err != nil {
			// (#655 R52) fabricated success: a failed INSERT answered 201
			// while the masking rule did not exist.
			writeError(w, http.StatusInternalServerError, "failed to persist dlp policy")
			return
		}
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (h *Handler) updateDLPPolicy(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 1 {
		writeError(w, http.StatusBadRequest, "policy id required")
		return
	}
	id := parts[len(parts)-1]
	if id == "" || id == "dlp" || id == "policies" {
		writeError(w, http.StatusBadRequest, "policy id required")
		return
	}

	var rule DLPPolicyRule
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rule.ID = id

	if h.memMapRepo != nil {
		data, _ := json.Marshal(rule)
		var m map[string]any
		json.Unmarshal(data, &m)
		err := h.memMapRepo.StoreJSON(r.Context(), "auth_dlp_policies", id, m)
		if err != nil {
			// (#655 R52) fabricated success: a failed UPSERT answered 200
			// while the OLD rule kept enforcing.
			writeError(w, http.StatusInternalServerError, "failed to persist dlp policy")
			return
		}
	}
	writeJSON(w, http.StatusOK, rule)
}

func (h *Handler) deleteDLPPolicy(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 1 {
		writeError(w, http.StatusBadRequest, "policy id required")
		return
	}
	id := parts[len(parts)-1]
	if id == "" || id == "dlp" || id == "policies" {
		writeError(w, http.StatusBadRequest, "policy id required")
		return
	}

	if h.memMapRepo != nil {
		err := h.memMapRepo.DeleteJSON(r.Context(), "auth_dlp_policies", id)
		if err != nil {
			// (#655 R52) fabricated success: a failed DELETE answered 204
			// while the rule kept masking PII.
			writeError(w, http.StatusInternalServerError, "failed to delete dlp policy")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDLPScan handles POST /api/v1/dlp/scan — test endpoint to scan a response body for PII.
func (h *Handler) handleDLPScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Use the gateway's PII detection (import-free standalone detection).
	matches := detectPII(req.Body)
	writeJSON(w, http.StatusOK, map[string]any{
		"matches":     matches,
		"match_count": len(matches),
		"scanned_at":  time.Now().UTC().Format(time.RFC3339),
	})
}

// (#470 R263) fixed PII patterns hoisted to package level - detectPII
// previously compiled all four on every scan call.
var (
	piiEmailRe  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	piiSSNRe    = regexp.MustCompile(`\d{3}-\d{2}-\d{4}`)
	piiAPIKeyRe = regexp.MustCompile(`(?:sk_live_|sk_test_|AKIA)[A-Za-z0-9]{16,}`)
	piiJWTRe    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
)

// detectPII scans a string for PII patterns (lightweight version for auth service).
func detectPII(input string) []map[string]string {
	matches := []map[string]string{}

	// Email
	for _, m := range piiEmailRe.FindAllString(input, -1) {
		matches = append(matches, map[string]string{"type": "email", "value": mask(m)})
	}
	// SSN
	for _, m := range piiSSNRe.FindAllString(input, -1) {
		matches = append(matches, map[string]string{"type": "ssn", "value": mask(m)})
	}
	// API key
	for _, m := range piiAPIKeyRe.FindAllString(input, -1) {
		matches = append(matches, map[string]string{"type": "api_key", "value": mask(m)})
	}
	// JWT
	for _, m := range piiJWTRe.FindAllString(input, -1) {
		matches = append(matches, map[string]string{"type": "jwt", "value": mask(m)})
	}

	return matches
}

func mask(s string) string {
	if len(s) > 8 {
		return s[:4] + "..." + s[len(s)-4:]
	}
	return "***"
}
