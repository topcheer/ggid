package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/identity/internal/service"
)

var vcIssuer = service.NewVCIssuer()

func (h *HTTPHandler) handleVCIssue(w http.ResponseWriter, r *http.Request) {
	// (#388 R193) SECURITY: issuance is admin-only - the sdjwt family
	// pattern (sdjwt_handler.go #114 R48): any authenticated user could
	// mint arbitrary issuer/subject/claims credentials signed with a
	// platform-held ed25519 key, because EnsureKey generates a key for ANY
	// self-reported issuer DID.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		IssuerDID      string         `json:"issuer_did"`
		SubjectDID     string         `json:"subject_did"`
		CredentialType string         `json:"credential_type"`
		Claims         map[string]any `json:"claims"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	vc, err := vcIssuer.IssueVC(req.IssuerDID, req.SubjectDID, req.CredentialType, req.Claims)
	if err != nil {
		slog.Error("vc issue failed", "error", err) // (#R199 V1) boundary log was missing - the bare 500 was the only record
		writeJSONError(w, http.StatusInternalServerError, "failed to issue credential")
		return
	}
	if err := vcIssuer.SignVC(vc, req.IssuerDID); err != nil {
		slog.Error("vc sign failed", "error", err) // (#R199 V1 sa-175 gap)
		writeJSONError(w, http.StatusInternalServerError, "signing failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(vc)
}

func (h *HTTPHandler) handleVCVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		VC        service.VerifiableCredential `json:"vc"`
		IssuerDID string                       `json:"issuer_did"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	err := vcIssuer.VerifyVC(&req.VC, req.IssuerDID)
	result := map[string]any{"valid": err == nil}
	if err != nil {
		result["error"] = "credential verification failed"
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func (h *HTTPHandler) handleVCList(w http.ResponseWriter, r *http.Request) {
	// (#388 R193 + #458 R247) platform-only: the VC store is an in-mem
	// issuer-keyed map with ZERO tenant attribution - a tenant:admin must
	// not enumerate another tenant's issuer credentials (#454 family).
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	issuerDID := r.URL.Query().Get("issuer")
	vcs := vcIssuer.ListIssuedVCs(issuerDID)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(vcs)
}

func (h *HTTPHandler) handleVCRevoke(w http.ResponseWriter, r *http.Request) {
	// (#388 R193 + #458 R247) SECURITY: revocation is an integrity
	// primitive over a zero-attribution store; vcIDs are predictable
	// (urn:vc:ggid:N), so a tenant:admin must not revoke another tenant's
	// credentials - platform-only (#454 family).
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeJSONError(w, http.StatusBadRequest, "vc id required")
		return
	}
	vcID := parts[len(parts)-1]
	reason := r.URL.Query().Get("reason")
	if reason == "" {
		reason = "revoked by admin"
	}
	vcIssuer.RevokeVC(vcID, reason)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "revoked", "id": vcID})
}

func (h *HTTPHandler) handleVCPresent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		HolderDID string   `json:"holder_did"`
		VCIDs     []string `json:"vc_ids"`
		Challenge string   `json:"challenge"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	vp := map[string]any{
		"@context":  []string{"https://www.w3.org/ns/credentials/v2"},
		"type":      []string{"VerifiablePresentation"},
		"holder":    req.HolderDID,
		"vc_ids":    req.VCIDs,
		"challenge": req.Challenge,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(vp)
}
