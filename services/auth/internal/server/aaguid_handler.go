package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
)

// aaguidRequest is the DTO for adding an AAGUID.
type aaguidRequest struct {
	AAGUID      string `json:"aaguid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
}

// SetAAGUIDAllowlistRepo injects the DB-backed repository.
func (h *Handler) SetAAGUIDAllowlistRepo(repo *repository.AAGUIDAllowlistRepository) {
	h.aaguidAllowlistRepo = repo
	// (#383 R189) wire the gate into WebAuthn registration finish if the
	// handler already exists (order-safe with the http.go construction side).
	if h.waHandler != nil {
		h.waHandler.SetAAGUIDGate(repo)
	}
}

// handleAAGUIDAllowlist handles GET/POST/DELETE for /api/v1/auth/webauthn/aaguid.
func (h *Handler) handleAAGUIDAllowlist(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/webauthn/aaguid")

	switch {
	case r.Method == http.MethodGet && (path == "" || path == "/"):
		h.listAAGUIDs(w, r)
	case r.Method == http.MethodPost && (path == "" || path == "/"):
		h.addAAGUID(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/"):
		h.removeAAGUID(w, r, strings.TrimPrefix(path, "/"))
	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

func (h *Handler) listAAGUIDs(w http.ResponseWriter, r *http.Request) {
	if h.aaguidAllowlistRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}
	records, err := h.aaguidAllowlistRepo.List(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to list AAGUIDs")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

func (h *Handler) addAAGUID(w http.ResponseWriter, r *http.Request) {
	var req aaguidRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	if len(req.Name) > 128 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "name too long (max 128)")
		return
	}
	if len(req.Description) > 1024 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "description too long (max 1024)")
		return
	}
	if req.AAGUID == "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "aaguid is required")
		return
	}
	if req.Name == "" {
		req.Name = req.AAGUID
	}
	if req.Status == "" {
		req.Status = repository.AAGUIDStatusApproved
	}
	// (R188 sa-132/sa-134 P2) status used to pass through verbatim: a
	// capitalized 'Approved' was stored with 201 while IsApproved compares
	// == 'approved' - the entry was LISTED but silently denied, and POST
	// is an upsert so garbage could flip an existing approved row. Mirror
	// of hr_connector_handler.go's enum whitelist.
	validStatuses := map[string]bool{
		repository.AAGUIDStatusApproved:   true,
		repository.AAGUIDStatusDenied:     true,
		repository.AAGUIDStatusDeprecated: true,
	}
	if !validStatuses[req.Status] {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"status must be approved, denied, or deprecated")
		return
	}

	rec := &repository.AAGUIDRecord{
		AAGUID:      req.AAGUID,
		Name:        req.Name,
		Description: req.Description,
		Status:      req.Status,
		AddedBy:     "admin",
	}

	if err := h.aaguidAllowlistRepo.Add(r.Context(), rec); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to add AAGUID")
		return
	}

	// Audit: AAGUID added to allowlist.
	h.publishAuditEventWithMeta(r,
		"webauthn.aaguid.add", "success",
		"aaguid_allowlist", rec.Name, uuid.Nil,
		map[string]any{"aaguid": rec.AAGUID, "status": rec.Status, "description": rec.Description},
	)

	writeJSON(w, http.StatusCreated, rec)
}

func (h *Handler) removeAAGUID(w http.ResponseWriter, r *http.Request, aaguid string) {
	if aaguid == "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "aaguid is required")
		return
	}
	if err := h.aaguidAllowlistRepo.Remove(r.Context(), aaguid); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to remove AAGUID")
		return
	}

	// Audit: AAGUID removed from allowlist.
	h.publishAuditEventWithMeta(r,
		"webauthn.aaguid.remove", "success",
		"aaguid_allowlist", aaguid, uuid.Nil,
		map[string]any{"aaguid": aaguid},
	)

	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

// CheckAAGUIDDuringRegistration is called from passkey registration to verify
// the authenticator's AAGUID is approved. If the allowlist is empty, all
// authenticators are allowed (default open policy).
// Returns true if approved, false otherwise.
func (h *Handler) CheckAAGUIDDuringRegistration(r *http.Request, aaguid string) bool {
	if h.aaguidAllowlistRepo == nil {
		return true // no repo = allow all.
	}
	return h.aaguidAllowlistRepo.IsApproved(r.Context(), aaguid)
}
