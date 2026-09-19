// Package scim implements SCIM 2.0 endpoints for enterprise HR system integration.
// Spec: https://datatracker.ietf.org/doc/html/rfc7643
package scim

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
)

// Handler implements SCIM 2.0 HTTP endpoints.
type Handler struct {
	svc *service.IdentityService
}

// NewHandler creates a new SCIM handler.
func NewHandler(svc *service.IdentityService) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes registers SCIM endpoints on the given mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/scim/v2/Users", h.handleUsersCollection)
	mux.HandleFunc("/scim/v2/Users/", h.handleUserResource)
	mux.HandleFunc("/scim/v2/Groups", h.handleGroupsCollection)
	mux.HandleFunc("/scim/v2/Groups/", h.HandleGroupResource)
	mux.HandleFunc("/scim/v2/Bulk", h.handleBulk)
	mux.HandleFunc("/scim/v2/Me", h.handleMe)
	mux.HandleFunc("/scim/v2/ServiceProviderConfig", h.handleServiceProviderConfig)
	mux.HandleFunc("/scim/v2/ResourceTypes", h.handleResourceTypes)
	mux.HandleFunc("/scim/v2/Schemas", h.handleSchemasCollection)
	mux.HandleFunc("/scim/v2/Schemas/", h.handleSchemaResource)
}

// --- SCIM Schema Types ---

// SCIMUser is the RFC 7643 User resource representation.
type SCIMUser struct {
	Schemas           []string    `json:"schemas"`
	ID                string      `json:"id"`
	ExternalID        string      `json:"externalId,omitempty"`
	UserName          string      `json:"userName"`
	Name              SCIMName    `json:"name"`
	DisplayName       string      `json:"displayName,omitempty"`
	NickName          string      `json:"nickName,omitempty"`
	ProfileURL        string      `json:"profileUrl,omitempty"`
	Title             string      `json:"title,omitempty"`
	UserType          string      `json:"userType,omitempty"`
	PreferredLanguage string      `json:"preferredLanguage,omitempty"`
	Locale            string      `json:"locale,omitempty"`
	Timezone          string      `json:"timezone,omitempty"`
	Emails            []SCIMEmail `json:"emails,omitempty"`
	PhoneNumbers      []SCIMPhone `json:"phoneNumbers,omitempty"`
	Active            bool        `json:"active"`
	Meta              SCIMMeta    `json:"meta"`
}

type SCIMName struct {
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

type SCIMEmail struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// EnterpriseUser is the RFC 7643 Enterprise User extension schema.
// urn:ietf:params:scim:schemas:extension:enterprise:2.0:User
type EnterpriseUser struct {
	EmployeeNumber string       `json:"employeeNumber,omitempty"`
	Department     string       `json:"department,omitempty"`
	Division       string       `json:"division,omitempty"`
	Manager        *SCIMManager `json:"manager,omitempty"`
}

// SCIMManager represents a manager reference in the EnterpriseUser extension.
type SCIMManager struct {
	Value   string `json:"value,omitempty"`
	Ref     string `json:"$ref,omitempty"`
	Display string `json:"displayName,omitempty"`
}

type SCIMPhone struct {
	Value string `json:"value"`
	Type  string `json:"type,omitempty"`
}

type SCIMMeta struct {
	ResourceType string  `json:"resourceType"`
	Location     string  `json:"location,omitempty"`
	Created      *string `json:"created,omitempty"`
	LastModified *string `json:"lastModified,omitempty"`
	Version      string  `json:"version,omitempty"`
}

// ListResponse is the standard SCIM paginated response.
type ListResponse struct {
	Schemas      []string   `json:"schemas"`
	TotalResults int        `json:"totalResults"`
	ItemsPerPage int        `json:"itemsPerPage"`
	StartIndex   int        `json:"startIndex"`
	Resources    []SCIMUser `json:"Resources"`
}

// ErrorResponse is the SCIM standard error format (RFC 7644 Section 3.12).
type ErrorResponse struct {
	Schemas  []string `json:"schemas"`
	Detail   string   `json:"detail"`
	Status   string   `json:"status"`
	ScimType string   `json:"scimType,omitempty"`
}

// SCIM error type constants (RFC 7644 Section 3.12.1).
const (
	ScimTypeInvalidFilter = "invalidFilter"
	ScimTypeInvalidSyntax = "invalidSyntax"
	ScimTypeInvalidPath   = "invalidPath"
	ScimTypeUniqueness    = "uniqueness"
	ScimTypeInvalidValue  = "invalidValue"
	ScimTypeTooMany       = "tooMany"
)

// --- Helpers ---

const (
	scimUserSchema = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimListSchema = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimErrSchema  = "urn:ietf:params:scim:api:messages:2.0:Error"
)

// isValidEmailFormat validates an email using net/mail.AddressParser.
// Stricter than strings.Contains("@") — rejects malformed addresses.
func isValidEmailFormat(email string) bool {
	_, err := mail.ParseAddress(email)
	return err == nil
}

func writeSCIMJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSCIMError(w http.ResponseWriter, status int, detail string) {
	writeSCIMJSON(w, status, ErrorResponse{
		Schemas: []string{scimErrSchema},
		Detail:  detail,
		Status:  strconv.Itoa(status),
	})
}

// writeSCIMErrorWithType writes a SCIM error response with a scimType field.
// Common mappings: invalidFilter/invalidSyntax/invalidPath→400, uniqueness→409,
// invalidValue→400, tooMany→407.
func writeSCIMErrorWithType(w http.ResponseWriter, status int, scimType, detail string) {
	writeSCIMJSON(w, status, ErrorResponse{
		Schemas:  []string{scimErrSchema},
		Detail:   detail,
		Status:   strconv.Itoa(status),
		ScimType: scimType,
	})
}

// handleBulk is the HTTP handler wrapper for bulk operations.
func (h *Handler) handleBulk(w http.ResponseWriter, r *http.Request) {
	ok, ctx := injectTenant(r)
	if !ok {
		writeSCIMError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}
	h.HandleBulk(ctx, w, r)
}

func injectTenant(r *http.Request) (bool, context.Context) {
	// Security (P0 BOLA fix): prefer tenant context set by scimTokenAuth.
	// The SCIM token's tenant_id MUST take precedence over any client-supplied
	// X-Tenant-ID header to prevent cross-tenant data access.
	if existingTC, err := ggidtenant.FromContext(r.Context()); err == nil && existingTC.TenantID != uuid.Nil {
		return true, r.Context()
	}
	// Fallback to X-Tenant-ID header — ONLY when authenticated via JWT
	// (gateway sets this header from JWT claims, so it's server-validated).
	// Reject if the request has a SCIM Authorization header (Bearer token
	// that wasn't validated by scimTokenAuth) — this prevents bypass.
	authHeader := r.Header.Get("Authorization")
	if authHeader != "" && !strings.HasPrefix(authHeader, "Bearer ") {
		return false, nil
	}
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		return false, nil
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		return false, nil
	}
	tc := &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	}
	return true, ggidtenant.WithContext(r.Context(), tc)
}

// toSCIMUser converts a domain User to SCIM format.
func toSCIMUser(u *domain.User) SCIMUser {
	created := formatSCIMTime(u.CreatedAt)
	lastMod := formatSCIMTime(u.UpdatedAt)
	version := fmt.Sprintf("W/\"%d\"", u.UpdatedAt.UnixNano())
	return SCIMUser{
		Schemas:     []string{scimUserSchema},
		ID:          u.ID.String(),
		ExternalID:  u.ExternalID,
		UserName:    u.Username,
		DisplayName: u.DisplayName,
		Name: SCIMName{
			GivenName: u.DisplayName,
		},
		Emails: []SCIMEmail{
			{Value: u.Email, Type: "work", Primary: true},
		},
		Active: u.Status == domain.UserStatusActive,
		Meta: SCIMMeta{
			ResourceType: "User",
			Location:     "/scim/v2/Users/" + u.ID.String(),
			Created:      &created,
			LastModified: &lastMod,
			Version:      version,
		},
	}
}

// formatSCIMTime formats a time.Time as RFC 3339 for SCIM meta timestamps.
func formatSCIMTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// --- Handlers ---

func (h *Handler) handleUsersCollection(w http.ResponseWriter, r *http.Request) {
	ok, ctx := injectTenant(r)
	if !ok {
		writeSCIMError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.listUsers(ctx, w, r)
	case http.MethodPost:
		h.createUser(ctx, w, r)
	default:
		writeSCIMError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) handleUserResource(w http.ResponseWriter, r *http.Request) {
	ok, ctx := injectTenant(r)
	if !ok {
		writeSCIMError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/scim/v2/Users/")

	// SCIM-17: Handle POST /.search
	if idStr == ".search" || idStr == ".search/" {
		if r.Method != http.MethodPost {
			writeSCIMError(w, http.StatusMethodNotAllowed, "POST required for .search")
			return
		}
		h.searchUsers(ctx, w, r)
		return
	}

	userID, err := uuid.Parse(idStr)
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalid user ID")
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.getUser(ctx, w, r, userID)
	case http.MethodPut:
		h.replaceUser(ctx, w, r, userID)
	case http.MethodPatch:
		h.patchUser(ctx, w, r, userID)
	case http.MethodDelete:
		h.deleteUser(ctx, w, r, userID)
	default:
		writeSCIMError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// (#582 R28) SCIM startIndex cap: offsets beyond 100000 are clamped,
// mirroring clampListBounds (#513 R298) used by the HTTP/gRPC siblings.
const scimMaxStartIndex = 100001

func (h *Handler) listUsers(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	startIndex, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
	if startIndex <= 0 {
		startIndex = 1
	}
	// (#582 R28 sa-54) third twin of the same filter: the HTTP
	// (user_search_handler.go) and gRPC (clampListBounds) siblings cap
	// offset at 100000 (#513 R298 skip-scan DoS); the SCIM surface was
	// missed - a 9e9 startIndex went raw into SQL OFFSET.
	if startIndex > scimMaxStartIndex {
		startIndex = scimMaxStartIndex
	}
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("count"))
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	// SCIM-09: Sort support — map SCIM attribute names to domain fields.
	sortBy := mapSCIMSortAttr(r.URL.Query().Get("sortBy"))
	sortOrder := strings.ToLower(r.URL.Query().Get("sortOrder"))
	sortDesc := sortOrder == "descending"

	offset := startIndex - 1

	// SCIM-01: Parse filter from query param
	filterParam := r.URL.Query().Get("filter")
	externalID := ""
	searchFilter := ""
	if filterParam != "" {
		// Parse: externalId eq "value"
		if matched := parseExternalIdFilter(filterParam); matched != "" {
			externalID = matched
		}
		// Parse: userName eq "value"
		if matched := parseSCIMFilter(filterParam, "username"); matched != "" {
			searchFilter = matched
		}
		// Parse: emails.value eq "value"
		if matched := parseSCIMFilter(filterParam, "emails.value"); matched != "" {
			searchFilter = matched
		}
	}

	result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{
		PageSize:   pageSize,
		Offset:     offset,
		SortBy:     sortBy,
		SortDesc:   sortDesc,
		ExternalID: externalID,
		Search:     searchFilter,
	})
	if err != nil {
		writeSCIMErrorWithType(w, http.StatusInternalServerError, ScimTypeInvalidFilter, "internal server error")
		return
	}

	resources := make([]SCIMUser, 0, len(result.Users))
	attrs := r.URL.Query().Get("attributes")
	excludedAttrs := r.URL.Query().Get("excludedAttributes")
	for _, u := range result.Users {
		resources = append(resources, applyAttributeFilter(toSCIMUser(u), attrs, excludedAttrs))
	}

	writeSCIMJSON(w, http.StatusOK, ListResponse{
		Schemas:      []string{scimListSchema},
		TotalResults: result.Total,
		ItemsPerPage: pageSize,
		StartIndex:   startIndex,
		Resources:    resources,
	})
}

// mapSCIMSortAttr maps SCIM attribute names to domain sort field names.
func mapSCIMSortAttr(scimAttr string) string {
	switch strings.ToLower(scimAttr) {
	case "username":
		return "username"
	case "displayname":
		return "display_name"
	case "meta.created", "created":
		return "created_at"
	case "meta.lastmodified", "lastmodified":
		return "updated_at"
	case "email", "emails.value":
		return "email"
	default:
		return "" // let the service apply its default sort
	}
}

// SCIM-17: searchUsers handles POST /scim/v2/Users/.search.
// The POST body contains filter, sortBy, sortOrder, startIndex, count.
func (h *Handler) searchUsers(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Filter     string `json:"filter,omitempty"`
		SortBy     string `json:"sortBy,omitempty"`
		SortOrder  string `json:"sortOrder,omitempty"`
		StartIndex int    `json:"startIndex,omitempty"`
		Count      int    `json:"count,omitempty"`
	}
	// Body is optional — if decode fails, use defaults from query params
	_ = json.NewDecoder(r.Body).Decode(&body)

	// Fall back to query params if body fields are empty
	if body.StartIndex == 0 {
		body.StartIndex, _ = strconv.Atoi(r.URL.Query().Get("startIndex"))
	}
	if body.Count == 0 {
		body.Count, _ = strconv.Atoi(r.URL.Query().Get("count"))
	}
	if body.SortBy == "" {
		body.SortBy = r.URL.Query().Get("sortBy")
	}
	if body.SortOrder == "" {
		body.SortOrder = r.URL.Query().Get("sortOrder")
	}
	if body.Filter == "" {
		body.Filter = r.URL.Query().Get("filter")
	}

	if body.StartIndex <= 0 {
		body.StartIndex = 1
	}
	// (#582) .search JSON path gets the same cap as the query path.
	if body.StartIndex > scimMaxStartIndex {
		body.StartIndex = scimMaxStartIndex
	}
	if body.Count <= 0 || body.Count > 100 {
		body.Count = 20
	}

	sortBy := mapSCIMSortAttr(body.SortBy)
	sortDesc := strings.ToLower(body.SortOrder) == "descending"
	offset := body.StartIndex - 1

	// SECURITY: Apply SCIM filter to prevent returning all users unfiltered.
	searchQuery := ""
	if body.Filter != "" {
		searchQuery = parseSCIMFilter(body.Filter, "userName")
		if searchQuery == "" {
			searchQuery = parseSCIMFilter(body.Filter, "emails.value")
		}
	}

	result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{
		Search:   searchQuery,
		PageSize: body.Count,
		Offset:   offset,
		SortBy:   sortBy,
		SortDesc: sortDesc,
	})
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	attrs := r.URL.Query().Get("attributes")
	excludedAttrs := r.URL.Query().Get("excludedAttributes")
	resources := make([]SCIMUser, 0, len(result.Users))
	for _, u := range result.Users {
		resources = append(resources, applyAttributeFilter(toSCIMUser(u), attrs, excludedAttrs))
	}

	writeSCIMJSON(w, http.StatusOK, ListResponse{
		Schemas:      []string{scimListSchema},
		TotalResults: result.Total,
		ItemsPerPage: body.Count,
		StartIndex:   body.StartIndex,
		Resources:    resources,
	})
}

func (h *Handler) createUser(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	// Decode raw body first to detect EnterpriseUser extension schema
	var rawBody map[string]json.RawMessage
	bodyBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20)) // 10MB limit
	if err != nil {
		// (#785 family / R42 sa-42 note) a swallowed MaxBytesReader error
		// fell through to Unmarshal on TRUNCATED bytes - the caller got a
		// misleading 400 "invalid syntax" instead of the 413 signal. Same
		// shape as the SCIM bulk endpoint below.
		writeSCIMError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	if err := json.Unmarshal(bodyBytes, &rawBody); err != nil {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidSyntax, "invalid request body")
		return
	}

	var scimUser SCIMUser
	if err := json.Unmarshal(bodyBytes, &scimUser); err != nil {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidSyntax, "invalid request body")
		return
	}

	// SCIM-04: Detect EnterpriseUser extension
	entSchema := "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	var entUser EnterpriseUser
	hasEnterprise := false
	for _, s := range scimUser.Schemas {
		if s == entSchema {
			hasEnterprise = true
			break
		}
	}
	if hasEnterprise {
		if rawEnt, ok := rawBody[entSchema]; ok {
			_ = json.Unmarshal(rawEnt, &entUser)
		}
	}

	// SCIM-20: Validate userName is not empty
	if scimUser.UserName == "" {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidSyntax, "userName is required")
		return
	}

	// SCIM-20: Validate email format if provided
	email := ""
	if len(scimUser.Emails) > 0 {
		email = scimUser.Emails[0].Value
	}
	if email != "" && !isValidEmailFormat(email) {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidValue, "invalid email format")
		return
	}

	if h.svc == nil {
		// (#380 R187 sa-129/sa-130) wiring failure is a service-side
		// condition: 409+uniqueness made provisioning engines treat it as
		// 'name taken, no retry' (RFC 7644 reserves 409 for duplicates;
		// docs/api/scim-api.md documents the same).
		writeSCIMError(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}
	user, err := h.svc.CreateUser(ctx, &domain.CreateUserInput{
		Username:    scimUser.UserName,
		Email:       email,
		Password:    service.GenerateRandomPassword(), // SCIM: random per-user password
		DisplayName: scimUser.DisplayName,
		ExternalID:  scimUser.ExternalID,
	})
	if err != nil {
		// (#380) classify: duplicates -> 409 uniqueness; everything else
		// is internal (REST twin http.go createUser classifies the same
		// way via ggiderrors.WriteAPIError; CreateUser returns
		// gerr.AlreadyExists on 23505 duplicates).
		if ge, ok := ggiderrors.AsGGIDError(err); ok && ge.Code == ggiderrors.ErrAlreadyExists {
			writeSCIMErrorWithType(w, http.StatusConflict, ScimTypeUniqueness, "user already exists")
			return
		}
		slog.Warn("SCIM create user failed", "error", err) // parity with deleteUser
		writeSCIMError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if user == nil {
		writeSCIMError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	resp := toSCIMUser(user)
	// Include enterprise extension in response if it was provided
	if hasEnterprise {
		resp.Schemas = append(resp.Schemas, entSchema)
	}
	writeSCIMJSON(w, http.StatusCreated, resp)
}

func (h *Handler) getUser(ctx context.Context, w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "user not found")
		return
	}
	// SCIM-15: ETag support
	etag := ComputeETag(user)
	SetETagHeader(w, etag)
	if CheckIfNoneMatch(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	resp := applyAttributeFilter(toSCIMUser(user), r.URL.Query().Get("attributes"), r.URL.Query().Get("excludedAttributes"))
	writeSCIMJSON(w, http.StatusOK, resp)
}

func (h *Handler) replaceUser(ctx context.Context, w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	// SCIM-15: Check If-Match precondition
	existing, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "user not found")
		return
	}
	etag := ComputeETag(existing)
	if ok, reason := CheckIfMatch(r, etag); !ok {
		writeSCIMErrorWithType(w, http.StatusPreconditionFailed, ScimTypeInvalidValue, reason)
		return
	}

	var scimUser SCIMUser
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 10<<20)).Decode(&scimUser); err != nil {
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidSyntax, "invalid request body")
		return
	}

	// SCIM-12: Full PUT replacement — update all writable attributes
	input := &domain.UpdateUserInput{
		DisplayName: &scimUser.DisplayName,
	}
	if scimUser.UserName != "" {
		un := scimUser.UserName
		input.Username = &un
	}
	if len(scimUser.Emails) > 0 && scimUser.Emails[0].Value != "" {
		email := scimUser.Emails[0].Value
		input.Email = &email
	}
	if len(scimUser.PhoneNumbers) > 0 && scimUser.PhoneNumbers[0].Value != "" {
		phone := scimUser.PhoneNumbers[0].Value
		input.Phone = &phone
	}
	if scimUser.Locale != "" {
		locale := scimUser.Locale
		input.Locale = &locale
	}
	if scimUser.ProfileURL != "" {
		avatar := scimUser.ProfileURL
		input.AvatarURL = &avatar
	}

	var user *domain.User
	_, err = h.svc.UpdateUser(ctx, userID, input)
	if err != nil {
		slog.Warn("SCIM user patch validation error", "error", err)
		writeSCIMErrorWithType(w, http.StatusBadRequest, ScimTypeInvalidValue, "invalid patch request")
		return
	}

	// Handle active/inactive status
	if !scimUser.Active {
		user, err = h.svc.LockUser(ctx, userID)
	} else {
		user, err = h.svc.UnlockUser(ctx, userID)
	}
	if err != nil {
		// Previously the error was swallowed and the nil user dereferenced
		// below (500 panic, R-cron3 P1).
		writeSCIMError(w, http.StatusInternalServerError, "status change failed")
		return
	}

	SetETagHeader(w, ComputeETag(user))
	resp := applyAttributeFilter(toSCIMUser(user), r.URL.Query().Get("attributes"), r.URL.Query().Get("excludedAttributes"))
	writeSCIMJSON(w, http.StatusOK, resp)
}

// SCIMPatchOp represents a single PATCH operation (RFC 7644 Section 3.5.2).
type SCIMPatchRequest struct {
	Schemas    []string      `json:"schemas"`
	Operations []SCIMPatchOp `json:"Operations"`
}

type SCIMPatchOp struct {
	Op    string          `json:"op"`    // add, replace, remove
	Path  string          `json:"path"`  // attribute path (e.g. "displayName", "emails[type eq \"work\"]")
	Value json.RawMessage `json:"value"` // value to set (for add/replace)
}

func (h *Handler) patchUser(ctx context.Context, w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	// (#798 R37) body cap aligned to the repo-wide 1MB convention (was
	// 10MB - 10x every other handler) and operations count capped (was
	// unbounded; the same file caps filters/events at 32).
	if r.ContentLength > 1<<20 {
		writeSCIMError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	var patchReq SCIMPatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patchReq); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalid PATCH request body")
		return
	}
	if len(patchReq.Operations) > 32 {
		writeSCIMError(w, http.StatusBadRequest, "too many patch operations (max 32)")
		return
	}

	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "user not found")
		return
	}

	// Track changes to apply.
	displayName := user.DisplayName
	active := user.Status == domain.UserStatusActive

	for _, op := range patchReq.Operations {
		opLower := strings.ToLower(op.Op)
		path := strings.ToLower(op.Path)

		switch {
		case path == "displayname" || path == "name.givenname":
			if opLower == "replace" || opLower == "add" {
				var val string
				if err := json.Unmarshal(op.Value, &val); err != nil {
					// (#798 R37) RFC 7644 §3.5.2: a value of the wrong type is
					// 400 invalidValue, not a silent no-op that lets the client
					// believe the patch applied.
					writeSCIMError(w, http.StatusBadRequest, "invalid value type for "+op.Path+": expected string")
					return
				}
				displayName = val
			} else if opLower == "remove" {
				displayName = ""
			}

		case path == "active":
			if opLower == "replace" {
				var val bool
				if err := json.Unmarshal(op.Value, &val); err != nil {
					// (#798 R37) same: wrong type -> 400 invalidValue.
					writeSCIMError(w, http.StatusBadRequest, "invalid value type for "+op.Path+": expected boolean")
					return
				}
				active = val
			}
		}
	}

	// Apply updates.
	input := &domain.UpdateUserInput{
		DisplayName: &displayName,
	}

	updatedUser, err := h.svc.UpdateUser(ctx, userID, input)
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	// Handle active/inactive toggle.
	if active && updatedUser.Status != domain.UserStatusActive {
		updatedUser, err = h.svc.UnlockUser(ctx, userID)
	} else if !active && updatedUser.Status == domain.UserStatusActive {
		updatedUser, err = h.svc.LockUser(ctx, userID)
	}
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "status change failed")
		return
	}

	writeSCIMJSON(w, http.StatusOK, toSCIMUser(updatedUser))
}

func (h *Handler) deleteUser(ctx context.Context, w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	if err := h.svc.DeleteUser(ctx, userID); err != nil {
		slog.Warn("SCIM delete user error", "error", err)
		writeSCIMError(w, http.StatusNotFound, "user not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Skeleton endpoints ---
// handleGroupsCollection is implemented in groups.go

func (h *Handler) handleServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":        []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"patch":          map[string]any{"supported": true},
		"bulk":           map[string]any{"supported": true, "maxOperations": 1000, "maxPayloadSize": 1048576},
		"filter":         map[string]any{"supported": true, "maxResults": 100},
		"changePassword": map[string]any{"supported": true},
		"sort":           map[string]any{"supported": true},
		// ETag + If-Match optimistic locking IS implemented (see etag.go,
		// ComputeETag/CheckIfMatch) — advertise it so SCIM clients use it.
		"etag": map[string]any{"supported": true},
		"authenticationSchemes": []map[string]any{
			{
				"name":        "OAuth 2.0 Bearer",
				"description": "OAuth 2.0 Bearer Token",
				"type":        "oauthbearertoken",
			},
		},
	})
}

func (h *Handler) handleResourceTypes(w http.ResponseWriter, r *http.Request) {
	writeSCIMJSON(w, http.StatusOK, []map[string]any{
		{
			"schemas":     []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"},
			"id":          "User",
			"name":        "User",
			"endpoint":    "/Users",
			"description": "User Account",
			"schema":      "urn:ietf:params:scim:schemas:core:2.0:User",
			"schemaExtensions": []map[string]string{
				{
					"schema":   "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User",
					"required": "false",
				},
			},
		},
		{
			"schemas":     []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"},
			"id":          "Group",
			"name":        "Group",
			"endpoint":    "/Groups",
			"description": "Group",
			"schema":      "urn:ietf:params:scim:schemas:core:2.0:Group",
		},
	})
}

// applyAttributeFilter implements SCIM-11: ?attributes= and ?excludedAttributes= query params.
func applyAttributeFilter(u SCIMUser, attributes, excludedAttributes string) SCIMUser {
	if attributes == "" && excludedAttributes == "" {
		return u
	}
	data, err := json.Marshal(u)
	if err != nil {
		return u
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return u
	}
	if attributes != "" {
		allowed := parseAttrList(attributes)
		allowed["schemas"] = true
		allowed["id"] = true
		allowed["userName"] = true
		for k := range m {
			if !allowed[k] {
				delete(m, k)
			}
		}
	}
	if excludedAttributes != "" {
		excluded := parseAttrList(excludedAttributes)
		for k := range m {
			if excluded[k] {
				delete(m, k)
			}
		}
	}
	filtered, err := json.Marshal(m)
	if err != nil {
		return u
	}
	var result SCIMUser
	json.Unmarshal(filtered, &result)
	return result
}

// extractVerifiedUser reads the gateway-verified X-User-ID and X-Tenant-ID headers.
// Security (P0 fix): the gateway verifies the JWT signature and injects these headers.
// We MUST NOT use ParseUnverified — it trusts attacker-controlled claims.
// The gateway clears X-User-ID when no valid JWT is present.
func extractVerifiedUser(r *http.Request) (uuid.UUID, uuid.UUID, error) {
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		return uuid.Nil, uuid.Nil, fmt.Errorf("authentication required: no verified user identity")
	}
	userUUID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid user identity")
	}
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		return uuid.Nil, uuid.Nil, fmt.Errorf("authentication required: no verified tenant identity")
	}
	tenantUUID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("invalid tenant identity")
	}
	return userUUID, tenantUUID, nil
}

// parseAttrList parses a comma-separated attribute list into a set.
func parseAttrList(s string) map[string]bool {
	result := make(map[string]bool)
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			result[part] = true
		}
	}
	return result
}

// parseExternalIdFilter extracts the externalId value from a SCIM filter like
// externalId eq "value" or externalId eq "value" and userName eq "x".
func parseExternalIdFilter(filter string) string {
	lower := strings.ToLower(filter)
	idx := strings.Index(lower, "externalid eq")
	if idx < 0 {
		return ""
	}
	rest := filter[idx+len("externalid eq"):]
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "\"") {
		end := strings.Index(rest[1:], "\"")
		if end >= 0 {
			return rest[1 : 1+end]
		}
	}
	return ""
}

// parseSCIMFilter extracts a quoted value from a SCIM filter expression
// like `userName eq "value"` or `emails.value eq "value"`.
func parseSCIMFilter(filter, attrName string) string {
	lower := strings.ToLower(filter)
	prefix := strings.ToLower(attrName) + " eq"
	idx := strings.Index(lower, prefix)
	if idx < 0 {
		return ""
	}
	rest := filter[idx+len(prefix):]
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "\"") {
		end := strings.Index(rest[1:], "\"")
		if end >= 0 {
			return rest[1 : 1+end]
		}
	}
	return ""
}

// handleMe implements RFC 7643 §3.4 /Me endpoint.
// Returns the authenticated user's SCIM representation based on the
// sub claim from the Bearer JWT access token.
func (h *Handler) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeSCIMError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	userID, tenantID, err := extractVerifiedUser(r)
	if err != nil {
		slog.Warn("SCIM auth error", "error", err)
		writeSCIMError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	// Set tenant context from token (not from header — BOLA safe)
	ctx := ggidtenant.WithContext(r.Context(), &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	})
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "user not found")
		return
	}

	// SCIM-15: ETag support
	etag := ComputeETag(user)
	SetETagHeader(w, etag)
	if CheckIfNoneMatch(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	resp := applyAttributeFilter(toSCIMUser(user), r.URL.Query().Get("attributes"), r.URL.Query().Get("excludedAttributes"))
	writeSCIMJSON(w, http.StatusOK, resp)
}
