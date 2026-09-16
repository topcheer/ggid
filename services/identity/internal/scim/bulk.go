// Package scim implements SCIM 2.0 Bulk operations per RFC 7644 Section 3.7.
package scim

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/services/identity/internal/domain"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
)

// BulkOperationRequest represents a single operation in a SCIM bulk request.
type BulkOperationRequest struct {
	Method  string          `json:"method"` // POST, PUT, PATCH, DELETE
	Path    string          `json:"path"`   // /Users, /Users/{id}, /Groups, /Groups/{id}
	BulkID  string          `json:"bulkId"` // client-generated correlation ID
	Data    json.RawMessage `json:"data"`   // resource body for POST/PUT/PATCH
	Version string          `json:"version,omitempty"`
}

// BulkRequest is the top-level SCIM bulk request.
type BulkRequest struct {
	Schemas      []string               `json:"schemas"`
	Operations   []BulkOperationRequest `json:"Operations"`
	FailOnErrors *int                   `json:"failOnErrors,omitempty"`
}

// BulkOperationResponse represents the result of one bulk operation.
type BulkOperationResponse struct {
	Location string          `json:"location,omitempty"`
	Method   string          `json:"method"`
	BulkID   string          `json:"bulkId,omitempty"`
	Version  string          `json:"version,omitempty"`
	Status   string          `json:"status"`             // HTTP status as string
	Response json.RawMessage `json:"response,omitempty"` // error detail on failure
}

// BulkResponse is the top-level SCIM bulk response.
type BulkResponse struct {
	Schemas    []string                `json:"schemas"`
	Operations []BulkOperationResponse `json:"Operations"`
}

const (
	maxBulkOperations  = 1000
	bulkSchema         = "urn:ietf:params:scim:api:messages:2.0:BulkRequest"
	bulkResponseSchema = "urn:ietf:params:scim:api:messages:2.0:BulkResponse"
)

// HandleBulk processes a SCIM bulk request (POST /scim/v2/Bulk).
func (h *Handler) HandleBulk(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	// SECURITY: Limit request body size to prevent memory exhaustion.
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB
	var req BulkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidSyntax, "invalid bulk request body")
		return
	}

	if len(req.Operations) == 0 {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidValue, "no operations provided")
		return
	}

	if len(req.Operations) > maxBulkOperations {
		writeSCIMErrorWithType(w, http.StatusRequestEntityTooLarge, ScimTypeTooMany,
			fmt.Sprintf("exceeded maximum of %d operations", maxBulkOperations))
		return
	}

	failOnErrors := -1
	if req.FailOnErrors != nil {
		failOnErrors = *req.FailOnErrors
	}

	// (#282 R114) deadline aligned to the gateway's effective boundary
	// (min(ResponseHeaderTimeout 20s, TimeoutMiddleware 30s) = 20s): the
	// loop is serial with no per-op ctx check and response headers are
	// only written after it finishes, so any bulk exceeding the boundary
	// got 502/504 with ZERO per-op status while completed deletes+quota
	// releases persisted (RFC 7644 per-op contract lost + retry
	// amplification). 15s leaves headroom under the 20s header deadline
	// so the partial response reaches the client.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	responses := make([]BulkOperationResponse, 0, len(req.Operations))
	errorCount := 0

	for i, op := range req.Operations {
		if err := ctx.Err(); err != nil {
			// Mark every remaining op honestly (RFC 7644 allows per-op
			// status) instead of aborting the whole batch invisibly.
			for _, rem := range req.Operations[i:] {
				payload, _ := json.Marshal(ErrorResponse{
					Schemas: []string{scimErrSchema},
					Detail:  "operation not attempted: bulk deadline exceeded",
					Status:  "408",
				})
				responses = append(responses, BulkOperationResponse{
					Method:   rem.Method,
					BulkID:   rem.BulkID,
					Status:   "408",
					Response: payload,
				})
			}
			break
		}
		resp, err := h.executeBulkOp(ctx, op)
		if err != nil {
			errorCount++
			resp.Response, _ = json.Marshal(ErrorResponse{
				Schemas: []string{scimErrSchema},
				Detail:  "operation failed",
				Status:  resp.Status,
			})
		}
		responses = append(responses, resp)

		// Check failOnErrors threshold
		if failOnErrors > 0 && errorCount >= failOnErrors {
			break
		}
	}

	writeSCIMJSON(w, http.StatusOK, BulkResponse{
		Schemas:    []string{bulkResponseSchema},
		Operations: responses,
	})
}

// executeBulkOp processes a single bulk operation and returns a response with status.
func (h *Handler) executeBulkOp(ctx context.Context, op BulkOperationRequest) (BulkOperationResponse, error) {
	resp := BulkOperationResponse{
		Method: op.Method,
		BulkID: op.BulkID,
	}

	switch op.Method {
	case "POST":
		return h.bulkCreateUser(ctx, op)
	case "PUT":
		return h.bulkReplaceUser(ctx, op)
	case "PATCH":
		return h.bulkPatchUser(ctx, op)
	case "DELETE":
		return h.bulkDeleteUser(ctx, op)
	default:
		resp.Status = "400"
		return resp, fmt.Errorf("unsupported method %q", op.Method)
	}
}

func (h *Handler) bulkCreateUser(ctx context.Context, op BulkOperationRequest) (BulkOperationResponse, error) {
	var scimUser SCIMUser
	if err := json.Unmarshal(op.Data, &scimUser); err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"},
			fmt.Errorf("invalid user data: %w", err)
	}

	email := ""
	if len(scimUser.Emails) > 0 {
		email = scimUser.Emails[0].Value
	}

	user, err := h.svc.CreateUser(ctx, &domain.CreateUserInput{
		Username:    scimUser.UserName,
		Email:       email,
		Password:    service.GenerateRandomPassword(),
		DisplayName: scimUser.DisplayName,
		ExternalID:  scimUser.ExternalID,
	})
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "409"}, err
	}

	return BulkOperationResponse{
		Method:   op.Method,
		BulkID:   op.BulkID,
		Status:   "201",
		Location: "/scim/v2/Users/" + user.ID.String(),
		Version:  fmt.Sprintf("W/\"%d\"", user.UpdatedAt.UnixNano()),
	}, nil
}

// checkBulkVersion (#797 R37) enforces the optimistic-concurrency
// precondition bulk operations carry as op.Version (RFC 7644): when the
// client supplies one it must match the CURRENT resource ETag, else the op
// fails 412 exactly like the single-op If-Match path (etag.go CheckIfMatch,
// handler.go SCIM-15). Previously Version was parsed and never checked, so
// a bulk PATCH/PUT raced a concurrent write with no guard: last writer
// silently clobbered the first (lost update; a deprovision active:false
// could be overwritten back by a concurrent profile write).
// Returns (ok, response): !ok response is the 412 to emit.
func checkBulkVersion(existing *domain.User, op BulkOperationRequest) (bool, BulkOperationResponse) {
	if op.Version == "" {
		return true, BulkOperationResponse{} // no precondition -> allowed
	}
	want := strings.TrimSpace(op.Version)
	current := ComputeETag(existing)
	if want == "*" || want == current {
		return true, BulkOperationResponse{}
	}
	// also accept a bare (non W/) form: W/"n" vs "n"
	if want == fmt.Sprintf("\"%d\"", existing.UpdatedAt.UnixNano()) {
		return true, BulkOperationResponse{}
	}
	return false, BulkOperationResponse{
		Method: op.Method, BulkID: op.BulkID, Status: "412",
	}
}

func (h *Handler) bulkReplaceUser(ctx context.Context, op BulkOperationRequest) (BulkOperationResponse, error) {
	userID, err := extractIDFromPath(op.Path)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"}, err
	}

	// SECURITY: Verify target user belongs to caller's tenant (BOLA protection).
	existing, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, err
	}
	if !userBelongsToCallerTenant(ctx, existing) {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, fmt.Errorf("user not found")
	}

	// (#797 R37) optimistic concurrency for the bulk channel.
	if ok, resp := checkBulkVersion(existing, op); !ok {
		return resp, fmt.Errorf("version precondition failed")
	}

	var scimUser SCIMUser
	if err := json.Unmarshal(op.Data, &scimUser); err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"},
			fmt.Errorf("invalid user data: %w", err)
	}

	// (#279 R113) a PUT (RFC 7644 full replace) previously persisted ONLY
	// displayName and returned 200 - userName/emails were silently dropped
	// and the etag was manufactured from a no-op write-back.
	input := &domain.UpdateUserInput{
		DisplayName: &scimUser.DisplayName,
	}
	if scimUser.UserName != "" {
		u := scimUser.UserName
		input.Username = &u
	}
	if len(scimUser.Emails) > 0 && scimUser.Emails[0].Value != "" {
		e := scimUser.Emails[0].Value
		input.Email = &e
	}
	user, err := h.svc.UpdateUser(ctx, userID, input)
	if err != nil {
		// (#279) honest per-op status: not every UpdateUser failure is
		// 'user not found' - conflicts/validation are not 404.
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
	}
	// active toggle mirrors the single-op PATCH contract (LockUser/UnlockUser).
	if scimUser.Active {
		if user.Status != domain.UserStatusActive {
			user, err = h.svc.UnlockUser(ctx, userID)
		}
	} else if user.Status == domain.UserStatusActive {
		user, err = h.svc.LockUser(ctx, userID)
	}
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
	}

	return BulkOperationResponse{
		Method:   op.Method,
		BulkID:   op.BulkID,
		Status:   "200",
		Location: "/scim/v2/Users/" + user.ID.String(),
		Version:  fmt.Sprintf("W/\"%d\"", user.UpdatedAt.UnixNano()),
	}, nil
}

func (h *Handler) bulkPatchUser(ctx context.Context, op BulkOperationRequest) (BulkOperationResponse, error) {
	userID, err := extractIDFromPath(op.Path)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"}, err
	}

	// SECURITY: Verify target user belongs to caller's tenant (BOLA protection).
	existing, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, err
	}
	if !userBelongsToCallerTenant(ctx, existing) {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, fmt.Errorf("user not found")
	}

	var patchReq PatchRequest
	if err := json.Unmarshal(op.Data, &patchReq); err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"},
			fmt.Errorf("invalid patch data: %w", err)
	}
	// (#798 D3 R37) the embedded Operations array needs its own cap: the
	// bulk envelope limits ops (1000) and body (10MB) but a SINGLE bulk op
	// could carry tens of thousands of embedded patch operations (~40 bytes
	// each) into applyOperations - the single-op PATCH path caps at 32 and
	// this channel is the same engine.
	if len(patchReq.Operations) > 32 {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"},
			fmt.Errorf("too many embedded patch operations (max 32)")
	}

	// (#797 R37) optimistic concurrency for the bulk channel (the second
	// GetUser this block used to issue carried no guard either).
	if ok, resp := checkBulkVersion(existing, op); !ok {
		return resp, fmt.Errorf("version precondition failed")
	}

	// (#797 R37) reuse the tenant-checked read above: the previous second
	// GetUser re-fetched the same row (redundant round trip AND a wider
	// read-modify-write window between it and the UpdateUser calls).
	user := existing

	// Apply patch operations to user attributes
	attrs := scimUserToAttrs(toSCIMUser(user))
	patched, err := ApplyPatch(attrs, patchReq.Operations)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"}, err
	}

	// Write back changed attributes. (#279 R113) previously ONLY
	// displayName was persisted, the UpdateUser error was discarded, and a
	// PATCH active:false (SCIM-driven deprovisioning) was a silent no-op
	// returning 200 - while the single-op PATCH handler honors active via
	// LockUser/UnlockUser (handler.go).
	patchedUser := PatchedAttrsToSCIMUser(patched)
	if patchedUser.DisplayName != "" && patchedUser.DisplayName != user.DisplayName {
		dn := patchedUser.DisplayName
		if user, err = h.svc.UpdateUser(ctx, userID, &domain.UpdateUserInput{DisplayName: &dn}); err != nil {
			return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
		}
	}
	if patchedUser.UserName != "" && patchedUser.UserName != user.Username {
		un := patchedUser.UserName
		if _, err = h.svc.UpdateUser(ctx, userID, &domain.UpdateUserInput{Username: &un}); err != nil {
			return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
		}
	}
	// active toggle - PatchedAttrsToSCIMUser maps it; honor the contract.
	if patchedUser.Active {
		if user.Status != domain.UserStatusActive {
			if user, err = h.svc.UnlockUser(ctx, userID); err != nil {
				return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
			}
		}
	} else if user.Status == domain.UserStatusActive {
		if user, err = h.svc.LockUser(ctx, userID); err != nil {
			return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "500"}, err
		}
	}

	return BulkOperationResponse{
		Method:   op.Method,
		BulkID:   op.BulkID,
		Status:   "200",
		Location: "/scim/v2/Users/" + userID.String(),
	}, nil
}

func (h *Handler) bulkDeleteUser(ctx context.Context, op BulkOperationRequest) (BulkOperationResponse, error) {
	userID, err := extractIDFromPath(op.Path)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "400"}, err
	}

	// SECURITY: Verify target user belongs to caller's tenant (BOLA protection).
	existing, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, err
	}
	if !userBelongsToCallerTenant(ctx, existing) {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, fmt.Errorf("user not found")
	}

	if err := h.svc.DeleteUser(ctx, userID); err != nil {
		return BulkOperationResponse{Method: op.Method, BulkID: op.BulkID, Status: "404"}, err
	}

	return BulkOperationResponse{
		Method: op.Method,
		BulkID: op.BulkID,
		Status: "204",
	}, nil
}

// userBelongsToCallerTenant checks whether a user's tenant matches the
// tenant in the request context. Returns false if the context has no tenant
// (fail-closed) to prevent cross-tenant BOLA in SCIM bulk operations.
func userBelongsToCallerTenant(ctx context.Context, user *domain.User) bool {
	tc, err := ggidtenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return false // fail-closed
	}
	return user.TenantID == tc.TenantID
}

// extractIDFromPath extracts the UUID from paths like "/Users/{id}" or "/Groups/{id}".
func extractIDFromPath(path string) (uuid.UUID, error) {
	// Path format: /Users/550e8400-e29b-41d4-a716-446655440000
	trimmed := path
	for len(trimmed) > 0 && (trimmed[0] == '/') {
		trimmed = trimmed[1:]
	}
	// Split by /
	segments := splitPath(trimmed)
	if len(segments) < 2 {
		return uuid.Nil, fmt.Errorf("invalid path %q: expected /ResourceType/{id}", path)
	}
	return uuid.Parse(segments[1])
}

func splitPath(s string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			if i > start {
				parts = append(parts, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		parts = append(parts, s[start:])
	}
	return parts
}

// scimUserToAttrs converts a SCIMUser to a map for patch processing.
func scimUserToAttrs(u SCIMUser) map[string]any {
	attrs := map[string]any{
		"id":          u.ID,
		"userName":    u.UserName,
		"displayName": u.DisplayName,
		"active":      u.Active,
	}
	if u.ExternalID != "" {
		attrs["externalId"] = u.ExternalID
	}
	if u.Name.GivenName != "" || u.Name.FamilyName != "" {
		nameMap := map[string]any{}
		if u.Name.GivenName != "" {
			nameMap["givenName"] = u.Name.GivenName
		}
		if u.Name.FamilyName != "" {
			nameMap["familyName"] = u.Name.FamilyName
		}
		attrs["name"] = nameMap
	}
	if len(u.Emails) > 0 {
		emails := make([]any, len(u.Emails))
		for i, e := range u.Emails {
			emails[i] = map[string]any{
				"value":   e.Value,
				"type":    e.Type,
				"primary": e.Primary,
			}
		}
		attrs["emails"] = emails
	}
	return attrs
}
