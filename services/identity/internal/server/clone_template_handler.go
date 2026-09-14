package server

import (
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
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
		if err := h.identityPolicyMap.Store(r.Context(), "identity_templates", tpl.ID, map[string]any{
			"source_user": tpl.SourceUser, "roles": tpl.Roles,
			"groups": tpl.Groups, "permissions": tpl.Permissions,
		}); err != nil {
			// (#641 R48) the GetUser error above is handled; the persist
			// error alone was swallowed before answering 201.
			writeServiceError(w, err)
			return
		}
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
	// (#447 R235 sa-98 residual) the fake-201 stub was harmless ungated;
	// a REAL user-creating write needs the same self-contained gates the
	// freeze arm got: tenant ctx 401 then admin scope 403 (the route is a
	// literal prefix and never reaches handleUserByID's adminOnlyWrite).
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		writeJSONError(w, http.StatusUnauthorized, "authentication and tenant context required")
		return
	}
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// (#53 batch-4 R234) real wiring: load the template its sibling
	// handleCloneTemplate persisted, create the user via the service funnel
	// (length caps + ASCII-email gate apply), return the one-time temp
	// password. The pre-501 stub fabricated a 201 with zero creation calls.
	if h.identityPolicyMap == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "template store unavailable")
		return
	}
	// pre-existing Get returns an empty map when the store is unwired and
	// (nil, err) on not-found - both are a 404 here.
	tpl, err := h.identityPolicyMap.Get(r.Context(), "identity_templates", req.TemplateID)
	if err != nil || len(tpl) == 0 {
		writeJSONError(w, http.StatusNotFound, "template not found")
		return
	}
	tempPwdBytes := make([]byte, 9)
	if _, err := crand.Read(tempPwdBytes); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to generate password")
		return
	}
	tempPwd := base64.RawURLEncoding.EncodeToString(tempPwdBytes)
	if req.Username == "" {
		req.Username = "tpl-" + req.TemplateID + "-" + base64.RawURLEncoding.EncodeToString(tempPwdBytes[:4])
	}
	user, err := h.svc.CreateUser(r.Context(), &domain.CreateUserInput{
		Username: req.Username, Email: req.Email, Password: tempPwd,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
	h.publishAuditEvent("user.create_from_template", "success", "user", user.ID, tc.TenantID, actorID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"status": "created", "user_id": user.ID, "temp_password": tempPwd,
	})
}
