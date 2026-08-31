package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type UserTemplate struct {
	ID          string    `json:"id"`
	SourceUser  string    `json:"source_user"`
	Roles       []string  `json:"roles"`
	Groups      []string  `json:"groups"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
}

func (h *HTTPHandler) handleCloneTemplate(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	tpl := &UserTemplate{
		ID: "tpl-" + uuid.New().String()[:8], SourceUser: userID.String(),
		Roles: []string{"developer"}, Groups: []string{"engineering"},
		Permissions: []string{"users.read", "policies.read"},
		CreatedAt:   time.Now().UTC(),
	}
	if h.identityPolicyMap != nil {
		h.identityPolicyMap.Store(r.Context(), "identity_templates", tpl.ID, map[string]any{
			"source_user": tpl.SourceUser, "roles": tpl.Roles,
			"groups": tpl.Groups, "permissions": tpl.Permissions,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"status": "created", "template": tpl, "source_username": user.Username})
}

func (h *HTTPHandler) handleCreateFromTemplate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		TemplateID string `json:"template_id"`
		Username   string `json:"username"`
		Email      string `json:"email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.TemplateID == "" || req.Email == "" {
		writeJSONError(w, http.StatusBadRequest, "template_id and email required")
		return
	}
	// (#53 batch, sa-120 P2-7 landed R54) this endpoint previously
	// fabricated 201 {status:created, temp_password} with ZERO
	// user-creation calls - the #121 JIT-MFA honesty class. Until a real
	// CreateUser path exists behind templates, fail honestly with 501.
	writeJSONError(w, http.StatusNotImplemented, "create-from-template is not implemented")
}
