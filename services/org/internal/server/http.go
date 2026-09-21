// Package httpserver provides REST API endpoints for the Org Service.
// These endpoints allow the Admin Console to manage organizations,
// departments, teams, and memberships via HTTP through the API Gateway.
package httpserver

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/httputil"
	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/repository"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
)

// HTTPServer exposes the Org Service as a REST API.
type HTTPServer struct {
	orgSvc           *service.OrgService
	deptSvc          *service.DeptService
	teamSvc          *service.TeamService
	memberSvc        *service.MembershipService
	tenantSvc        *service.TenantService
	auditPublisher   *audit.Publisher
	roleBindingStore OrgRoleBindingStore // (#578 R27) durable org role bindings (nil = unwired)
}

// SetRoleBindingStore injects the durable role-binding store (PG-backed
// in production; migration 069). Test doubles use the same seam.
func (s *HTTPServer) SetRoleBindingStore(st OrgRoleBindingStore) {
	s.roleBindingStore = st
}

// NewHTTPServer creates a new Org Service HTTP server.
// natsURL comes from the single config source (cfg.NATSURL in cmd/main):
// before #543 W5 (R314) this constructor read os.Getenv("NATS_URL")
// directly with NO default, while the main path used cfg.NATSURL with a
// default - one env var, two opposite semantics (the HTTP publisher
// silently disabled while main dialed its default). Empty string disables
// the publisher (best-effort, same as before).
func NewHTTPServer(orgSvc *service.OrgService, deptSvc *service.DeptService, teamSvc *service.TeamService, memberSvc *service.MembershipService, tenantSvc *service.TenantService, natsURL string) *HTTPServer {
	s := &HTTPServer{orgSvc: orgSvc, deptSvc: deptSvc, teamSvc: teamSvc, memberSvc: memberSvc, tenantSvc: tenantSvc}
	if natsURL != "" {
		if pub, err := audit.NewPublisher(context.Background(), natsURL); err == nil {
			s.auditPublisher = pub
			log.Println("Org: audit publisher connected to NATS")
		} else {
			log.Printf("Org: audit publisher disabled (%v)", err)
		}
	}
	return s
}

// RegisterRoutes registers all Org Service HTTP routes on the given mux.
func (s *HTTPServer) RegisterRoutes(mux *http.ServeMux) {
	// Organizations
	mux.HandleFunc("/api/v1/orgs", s.handleOrgs)
	mux.HandleFunc("/api/v1/organizations", s.handleOrgs)
	mux.HandleFunc("/api/v1/orgs/tree", s.handleFullTree)
	mux.HandleFunc("/api/v1/orgs/tree-with-members", s.handleOrgTreeWithMembers)
	mux.HandleFunc("/api/v1/organizations/", s.handleOrgRoleBindings)
	mux.HandleFunc("/api/v1/orgs/", s.handleOrgByID)
	// Departments
	mux.HandleFunc("/api/v1/departments", s.handleDepartments)
	mux.HandleFunc("/api/v1/departments/", s.handleDepartmentByID)
	// Teams
	mux.HandleFunc("/api/v1/teams", s.handleTeams)
	mux.HandleFunc("/api/v1/teams/", s.handleTeamByID)
	mux.HandleFunc("/api/v1/org/cost-centers", s.handleCostCenters)
	mux.HandleFunc("/api/v1/org/budget-tracking", s.handleBudgetTracking)
	mux.HandleFunc("/api/v1/org/reporting-structure", s.handleReportingStructure)
	mux.HandleFunc("/api/v1/org/team-insights", s.handleTeamInsights)
	mux.HandleFunc("/api/v1/org/vendors", s.handleVendors)
	mux.HandleFunc("/api/v1/org/department-analytics", s.handleDepartmentAnalytics)
	mux.HandleFunc("/api/v1/org/tenants/migrate", s.handleTenantMigrate)
	mux.HandleFunc("/api/v1/org/tenants/suspend", s.handleSuspendTenant)
	mux.HandleFunc("/api/v1/org/tenants/activate", s.handleActivateTenant)
	mux.HandleFunc("/api/v1/org/stats/membership-trends", s.handleMembershipTrends)
	mux.HandleFunc("/api/v1/org/memberships", s.handleMemberships)
}

// GET /api/v1/orgs/tree?tenant_id=X&depth=N — returns full org tree as nested structure
func (s *HTTPServer) handleFullTree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: use gateway-validated X-Tenant-ID header, not client-controlled query param.
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}

	depth := 0 // 0 = unlimited
	if d := r.URL.Query().Get("depth"); d != "" {
		if parsed, err := strconv.Atoi(d); err == nil && parsed > 0 {
			depth = parsed
		}
	}

	// (#572-family R36) single round trip bounded at 2000 - replaced the
	// serial OFFSET paging loop (up to 10 round trips/request, O(n^2) scan
	// cost); the #694 R67 correctness bound is preserved inside
	// ListAllForTree.
	// (#1005 R79) truncated=true tells the caller the 2000-org bound was
	// hit and the tree is incomplete - previously the cut was silent.
	orgs, truncated, err := s.orgSvc.ListAllForTree(r.Context(), tenantID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load organizations")
		return
	}

	// Build nested tree structure
	tree := buildOrgTree(orgs, depth)
	writeJSON(w, http.StatusOK, map[string]any{
		"tree":      tree,
		"count":     len(orgs),
		"depth":     depth,
		"truncated": truncated,
	})
}

// orgTreeNode represents a node in the org tree response.
type orgTreeNode struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Path     string         `json:"path"`
	ParentID *string        `json:"parent_id,omitempty"`
	Children []*orgTreeNode `json:"children,omitempty"`
}

func buildOrgTree(orgs []*domain.Organization, maxDepth int) []*orgTreeNode {
	nodeMap := make(map[uuid.UUID]*orgTreeNode)
	var roots []*orgTreeNode

	// Create all nodes
	for _, org := range orgs {
		node := &orgTreeNode{
			ID:       org.ID.String(),
			Name:     org.Name,
			Path:     org.Path,
			Children: []*orgTreeNode{},
		}
		if org.ParentID != nil {
			pid := org.ParentID.String()
			node.ParentID = &pid
		}
		nodeMap[org.ID] = node
	}

	// Link children to parents
	for _, org := range orgs {
		if org.ParentID == nil {
			roots = append(roots, nodeMap[org.ID])
		} else if parent, ok := nodeMap[*org.ParentID]; ok {
			parent.Children = append(parent.Children, nodeMap[org.ID])
		} else {
			// Orphan node (parent not in result set) — treat as root
			roots = append(roots, nodeMap[org.ID])
		}
	}

	// Apply depth limit
	if maxDepth > 0 {
		for _, root := range roots {
			pruneTree(root, maxDepth, 1)
		}
	}

	return roots
}

func pruneTree(node *orgTreeNode, maxDepth, currentDepth int) {
	if currentDepth >= maxDepth {
		node.Children = nil
		return
	}
	for _, child := range node.Children {
		pruneTree(child, maxDepth, currentDepth+1)
	}
}

// ===== Organizations =====

func (s *HTTPServer) handleOrgs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		s.createOrg(w, r)
	case http.MethodGet:
		s.listOrgs(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleOrgByID(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/orgs/")
	// Special case: /api/v1/orgs/departments (not an org ID)
	if idStr == "departments" || strings.HasPrefix(idStr, "departments/") {
		s.handleDepartments(w, r)
		return
	}
	// Sub-paths: /api/v1/orgs/{id}/members, /api/v1/orgs/{id}/tree
	parts := strings.SplitN(idStr, "/", 2)
	orgIDStr := parts[0]
	if orgIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "organization ID is required")
		return
	}
	id, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid organization ID")
		return
	}

	// Handle sub-paths
	if len(parts) == 2 {
		subPath := parts[1]
		if subPath == "members" {
			s.handleOrgMembers(w, r, id)
			return
		}
		if subPath == "members/import" {
			s.handleMemberImport(w, r, id)
			return
		}
		if subPath == "members/export" {
			s.handleMemberExport(w, r, id)
			return
		}
		if subPath == "roles" {
			s.handleOrgRoles(w, r, id)
			return
		}
		if subPath == "departments/tree" {
			s.handleDeptTree(w, r)
			return
		}
		// Handle members/{userId} and roles/{roleId} sub-paths
		subParts := strings.SplitN(subPath, "/", 2)
		if len(subParts) == 2 {
			// (#511 R296) literal bulk sub-paths are checked BEFORE the
			// generic members/{userId} dispatch: "bulk"/"bulk-remove" are
			// action segments, not member IDs - the generic branch below
			// used to swallow them and shadowed the bulk handlers into
			// dead code on BOTH twin prefixes (organizations/ rewrites to
			// orgs/ before this dispatch).
			if subParts[0] == "members" && subParts[1] == "bulk" {
				s.handleBulkAddMembers(w, r, id)
				return
			}
			if subParts[0] == "members" && strings.HasPrefix(subParts[1], "bulk-remove") {
				s.handleBulkRemoveMembers(w, r, id)
				return
			}
			if subParts[0] == "members" {
				s.handleOrgMemberByID(w, r, id, subParts[1])
				return
			}
			if subParts[0] == "roles" {
				s.handleOrgRoleByID(w, r, id, subParts[1])
				return
			}
			if subParts[0] == "inherit" {
				s.handleOrgInherit(w, r, id, subParts[1])
				return
			}
			if subParts[0] == "stats" {
				s.handleOrgStats(w, r, id)
				return
			}
		}
		if subPath == "tree" {
			s.handleOrgTree(w, r, id)
			return
		}
		if subPath == "subtree" {
			s.handleOrgSubtree(w, r, id)
			return
		}
		if subPath == "restructure" {
			s.handleOrgRestructure(w, r)
			return
		}
		if subPath == "access-matrix" {
			s.handleOrgAccessMatrix(w, r, id)
			return
		}
		writeJSONError(w, http.StatusNotFound, "unknown sub-path")
		return
	}

	switch r.Method {
	case http.MethodGet:
		org, err := s.orgSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		// SECURITY: verify org belongs to caller's tenant (fail-closed)
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else if org.TenantID != tid {
			writeJSONError(w, http.StatusNotFound, "organization not found")
			return
		}
		writeJSON(w, http.StatusOK, orgToJSON(org))
	case http.MethodDelete:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		// SECURITY: verify org belongs to caller's tenant before delete (fail-closed)
		org, err := s.orgSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else if org.TenantID != tid {
			writeJSONError(w, http.StatusNotFound, "organization not found")
			return
		}
		if err := s.orgSvc.Delete(r.Context(), id, s.getTenantID(r)); err != nil {
			writeServiceError(w, err)
			return
		}
		s.publishAuditEvent("org.delete", "success", "organization", id, uuid.Nil)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPut:
		s.updateOrg(w, r, id)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) updateOrg(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	// (#214 R84) structural mutation: admin scope required
	if !s.requireOrgAdmin(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	org, err := s.orgSvc.Get(r.Context(), id, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// SECURITY: verify org belongs to caller's tenant (fail-closed)
	if tid, ok := s.requireTenant(w, r); !ok {
		return
	} else if org.TenantID != tid {
		writeJSONError(w, http.StatusNotFound, "organization not found")
		return
	}
	if req.Name != "" {
		// (#785 V1 R32) sibling of the #689 R66 teams fix: an over-long name
		// reached pgx and surfaced as a 500 (organizations.name VARCHAR(200)).
		if len(req.Name) > 200 {
			writeJSONError(w, http.StatusBadRequest, "name too long (max 200)")
			return
		}
		org.Name = req.Name
	}
	updated, err := s.orgSvc.Update(r.Context(), org)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, orgToJSON(updated))
}

// requireOrgAdmin (#214 R84) gates structural/membership mutations behind
// tenant:admin|platform:admin - the gateway admin-gate axes cover neither
// the /api/v1/orgs alias nor departments/teams, so ownership alone let any
// tenant member (incl. read-only Viewer) delete org units, rewrite
// inheritance, and bulk-change membership. Mirrors org_role_binding (#94).
func (s *HTTPServer) requireOrgAdmin(w http.ResponseWriter, r *http.Request) bool {
	scopes := r.Header.Get("X-Scopes")
	if !hasScope(scopes, "platform:admin") && !hasScope(scopes, "tenant:admin") {
		writeJSONError(w, http.StatusForbidden, "admin scope required to modify org structure or membership")
		return false
	}
	return true
}

func (s *HTTPServer) handleOrgMembers(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	// SECURITY: verify org belongs to caller's tenant before any operation
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		// (#214 R84) membership mutation is an admin operation
		if !s.requireOrgAdmin(w, r) {
			return
		}
		var req struct {
			UserID string `json:"user_id"`
			Title  string `json:"title"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		userID, err := uuid.Parse(req.UserID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		// (#785 V3 R32) memberships.title VARCHAR(100) - same overflow
		// family as V1/V2.
		if len(req.Title) > 100 {
			writeJSONError(w, http.StatusBadRequest, "title too long (max 100)")
			return
		}
		// SECURITY: use tenant from verified header, not from request body
		tenantID := s.getTenantID(r)
		mem, err := s.memberSvc.Invite(r.Context(), &domain.Membership{
			UserID:   userID,
			TenantID: tenantID,
			OrgID:    orgID,
			Title:    req.Title,
		})
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, membershipToJSON(mem))
	case http.MethodGet:
		// SECURITY: use caller's verified tenant ID, not query param
		tid := s.getTenantID(r)
		// (#709 R72) was a hardcoded List(1,100) with zero paging params and
		// no total: tenant member directories silently truncated at 100.
		page, limit := parsePageParams(r, 100)
		members, err := s.memberSvc.List(r.Context(), repository.ListMembersFilter{
			TenantID: tid, OrgID: &orgID,
		}, page, limit)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		result := make([]map[string]any, len(members))
		for i, m := range members {
			result[i] = membershipToJSON(m)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"members":   result,
			"page":      page,
			"limit":     limit,
			"truncated": len(members) == limit, // (#709 R72) honest truncation signal
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleOrgTree(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}
	subTree, err := s.orgSvc.GetSubTree(r.Context(), tenantID, orgID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// (#801 R38) the dept list error was discarded (200 + empty departments
	// with no log) - users could not tell "no departments" from "query
	// failed". Propagate honestly.
	depts, derr := s.deptSvc.ListByOrg(r.Context(), orgID, s.tenantPtr(r))
	if derr != nil {
		writeServiceError(w, derr)
		return
	}

	orgs := make([]map[string]any, len(subTree))
	for i, o := range subTree {
		orgs[i] = orgToJSON(o)
	}
	departments := make([]map[string]any, len(depts))
	for i, d := range depts {
		departments[i] = deptToJSON(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"organizations": orgs,
		"departments":   departments,
	})
}

// handleOrgSubtree returns all descendants of an org node.
// GET /api/v1/orgs/{id}/subtree
func (s *HTTPServer) handleOrgSubtree(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}
	subTree, err := s.orgSvc.GetSubTree(r.Context(), tenantID, orgID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	orgs := make([]map[string]any, len(subTree))
	for i, o := range subTree {
		orgs[i] = orgToJSON(o)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"root_id":       orgID.String(),
		"organizations": orgs,
		"count":         len(orgs),
	})
}

// handleOrgRestructure moved an org node to a new parent.
// Uses existing implementation in restructure_handler.go.

// handleOrgAccessMatrix returns the access matrix for an org node.
// GET /api/v1/orgs/{id}/access-matrix
func (s *HTTPServer) handleOrgAccessMatrix(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// SECURITY: verify org belongs to caller's tenant (fail-closed)
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	org, err := s.orgSvc.Get(r.Context(), orgID, s.tenantPtr(r))
	if err != nil {
		// Return 404 for not-found instead of leaking 500 to client
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("organization not found: %s", orgID))
		return
	}
	// Return org info + member count using memberships table.
	orgs, err := s.orgSvc.GetSubTree(r.Context(), org.TenantID, orgID)
	if err != nil {
		slog.Error("org: access matrix failed", "org_id", orgID, "err", err)
		writeJSONError(w, http.StatusInternalServerError, "access matrix failed")
		return
	}

	// Query memberships for this org
	type member struct {
		UserID string `json:"user_id"`
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	var members []member
	// Try memberships table (actual table name in DB)
	_ = s.orgSvc // keep reference
	// Use memberSvc to list members
	amPage, amLimit := parsePageParams(r, 100) // (#709 R72) was hardcoded 1,100
	memList, memErr := s.memberSvc.List(r.Context(), repository.ListMembersFilter{
		TenantID: org.TenantID, OrgID: &orgID,
	}, amPage, amLimit)
	if memErr == nil {
		for _, m := range memList {
			members = append(members, member{
				UserID: m.UserID.String(),
				Title:  m.Title,
				Status: string(m.Status),
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"org_id":        orgID.String(),
		"tenant_id":     org.TenantID.String(),
		"org_name":      org.Name,
		"subtree_count": len(orgs),
		"members":       members,
		"member_count":  len(members), // count of the returned page (#709 R72)
		"truncated":     len(members) == amLimit,
	})
}

func (s *HTTPServer) createOrg(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TenantID string `json:"tenant_id"`
		ParentID string `json:"parent_id"`
		Name     string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// SECURITY (R13): tenant from verified header — body tenant_id is
	// ignored (cross-tenant org creation, R6/R9 residual).
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}
	// (#785 V-completeness R32) create-side cap: the update-side cap landed
	// earlier this round; organizations.name VARCHAR(200).
	if len(req.Name) > 200 {
		writeJSONError(w, http.StatusBadRequest, "name too long (max 200)")
		return
	}

	org := &domain.Organization{TenantID: tenantID, Name: req.Name}
	if req.ParentID != "" {
		pid, err := uuid.Parse(req.ParentID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid parent_id")
			return
		}
		org.ParentID = &pid
	}

	created, err := s.orgSvc.Create(r.Context(), org)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	s.publishAuditEvent("org.create", "success", "organization", created.ID, created.TenantID)
	writeJSON(w, http.StatusCreated, orgToJSON(created))
}

func (s *HTTPServer) listOrgs(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}

	orgs, err := s.orgSvc.List(r.Context(), tenantID, 1, 200)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(orgs))
	for i, org := range orgs {
		result[i] = orgToJSON(org)
	}
	writeJSON(w, http.StatusOK, map[string]any{"organizations": result})
}

// ===== Departments =====

func (s *HTTPServer) handleDepartments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		s.createDept(w, r)
	case http.MethodGet:
		s.listDepts(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleDepartmentByID(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/departments/")
	if idStr == "" {
		writeJSONError(w, http.StatusBadRequest, "department ID is required")
		return
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid department ID")
		return
	}

	switch r.Method {
	case http.MethodGet:
		dept, err := s.deptSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		// SECURITY: verify dept's parent org belongs to caller's tenant (fail-closed)
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else {
			parentOrg, err := s.orgSvc.Get(r.Context(), dept.OrgID, s.tenantPtr(r))
			if err != nil || parentOrg.TenantID != tid {
				writeJSONError(w, http.StatusNotFound, "department not found")
				return
			}
		}
		writeJSON(w, http.StatusOK, deptToJSON(dept))
	case http.MethodPut:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		s.updateDept(w, r, id)
	case http.MethodDelete:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		// SECURITY: verify dept's parent org belongs to caller's tenant before delete (fail-closed)
		dept, err := s.deptSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else {
			parentOrg, err := s.orgSvc.Get(r.Context(), dept.OrgID, s.tenantPtr(r))
			if err != nil || parentOrg.TenantID != tid {
				writeJSONError(w, http.StatusNotFound, "department not found")
				return
			}
		}
		if err := s.deptSvc.Delete(r.Context(), id, s.getTenantID(r)); err != nil {
			writeServiceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) createDept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrgID     string `json:"org_id"`
		ParentID  string `json:"parent_id"`
		Name      string `json:"name"`
		ManagerID string `json:"manager_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	orgID, err := uuid.Parse(req.OrgID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}
	// (#785 V-completeness R32) departments.name VARCHAR(200) - the create
	// side had no cap (update side landed earlier this round).
	if len(req.Name) > 200 {
		writeJSONError(w, http.StatusBadRequest, "name too long (max 200)")
		return
	}
	// SECURITY: verify org belongs to caller's tenant before creating dept
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	dept := &domain.Department{OrgID: orgID, Name: req.Name}
	if req.ParentID != "" {
		pid, err := uuid.Parse(req.ParentID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid parent_id")
			return
		}
		dept.ParentID = &pid
	}
	if req.ManagerID != "" {
		mid, err := uuid.Parse(req.ManagerID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid manager_id")
			return
		}
		dept.ManagerID = &mid
	}

	created, err := s.deptSvc.Create(r.Context(), dept, s.getTenantID(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, deptToJSON(created))
}

func (s *HTTPServer) listDepts(w http.ResponseWriter, r *http.Request) {
	orgIDStr := r.URL.Query().Get("org_id")
	if orgIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "org_id query parameter is required")
		return
	}
	orgID, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}
	// SECURITY: verify org belongs to caller's tenant
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	depts, err := s.deptSvc.ListByOrg(r.Context(), orgID, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(depts))
	for i, d := range depts {
		result[i] = deptToJSON(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"departments": result})
}

// ===== Teams =====

func (s *HTTPServer) handleTeams(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		s.createTeam(w, r)
	case http.MethodGet:
		s.listTeams(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleTeamByID(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/teams/")
	if idStr == "" {
		writeJSONError(w, http.StatusBadRequest, "team ID is required")
		return
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid team ID")
		return
	}

	switch r.Method {
	case http.MethodGet:
		team, err := s.teamSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		// SECURITY: verify team's parent org belongs to caller's tenant (fail-closed)
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else {
			parentOrg, err := s.orgSvc.Get(r.Context(), team.OrgID, s.tenantPtr(r))
			if err != nil || parentOrg.TenantID != tid {
				writeJSONError(w, http.StatusNotFound, "team not found")
				return
			}
		}
		writeJSON(w, http.StatusOK, teamToJSON(team))
	case http.MethodPut:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		s.updateTeam(w, r, id)
	case http.MethodDelete:
		// (#214 R84) structural mutation: admin scope required
		if !s.requireOrgAdmin(w, r) {
			return
		}
		// SECURITY: verify team's parent org belongs to caller's tenant (fail-closed)
		team, err := s.teamSvc.Get(r.Context(), id, s.tenantPtr(r))
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if tid, ok := s.requireTenant(w, r); !ok {
			return
		} else {
			parentOrg, err := s.orgSvc.Get(r.Context(), team.OrgID, s.tenantPtr(r))
			if err != nil || parentOrg.TenantID != tid {
				writeJSONError(w, http.StatusNotFound, "team not found")
				return
			}
		}
		if err := s.teamSvc.Delete(r.Context(), id, s.getTenantID(r)); err != nil {
			writeServiceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// validateTeamFields (#689 R66) length caps at the handler boundary:
// teams.name is VARCHAR(100) (mig 001:65) - an over-long name used to
// reach pgx and surface as a 500; description is TEXT but unbounded up to
// the 1MB body limit. 400 with a clear message instead.
func validateTeamFields(w http.ResponseWriter, name, description string) bool {
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return false
	}
	if len(name) > 100 {
		writeJSONError(w, http.StatusBadRequest, "name exceeds 100 characters")
		return false
	}
	if len(description) > 4096 {
		writeJSONError(w, http.StatusBadRequest, "description exceeds 4096 characters")
		return false
	}
	return true
}

func (s *HTTPServer) createTeam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrgID       string `json:"org_id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		CreatedBy   string `json:"created_by"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	orgID, err := uuid.Parse(req.OrgID)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}
	// SECURITY: verify org belongs to caller's tenant before creating team
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	createdBy, err := uuid.Parse(req.CreatedBy)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid created_by")
		return
	}
	if !validateTeamFields(w, req.Name, req.Description) {
		return
	}

	created, err := s.teamSvc.Create(r.Context(), &domain.Team{
		OrgID:       orgID,
		Name:        req.Name,
		Description: req.Description,
		CreatedBy:   createdBy,
	}, s.getTenantID(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, teamToJSON(created))
}

// parseIntDefault parses a query param with a fallback (#374 R179).
func parseIntDefault(v string, def int) int {
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	return def
}

func (s *HTTPServer) listTeams(w http.ResponseWriter, r *http.Request) {
	orgIDStr := r.URL.Query().Get("org_id")
	if orgIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "org_id query parameter is required")
		return
	}
	orgID, err := uuid.Parse(orgIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid org_id")
		return
	}
	// SECURITY: verify org belongs to caller's tenant
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	// (#374 R179) the handler used to hardcode (1, 100) and omit any
	// total - teams beyond the 100th were unreachable AND undetectable.
	// (#711 R73) paging vocab unified with the #709 canon (?limit, 200
	// clamp); ?page_size stays as a legacy alias for pre-canon callers.
	page := parseIntDefault(r.URL.Query().Get("page"), 1)
	limit := parseIntDefault(r.URL.Query().Get("limit"), 50)
	if v := r.URL.Query().Get("page_size"); v != "" && r.URL.Query().Get("limit") == "" {
		limit = parseIntDefault(v, 50)
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	teams, total, err := s.teamSvc.List(r.Context(), orgID, page, limit, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	result := make([]map[string]any, len(teams))
	for i, t := range teams {
		result[i] = teamToJSON(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": result, "total": total})
}

func (s *HTTPServer) updateDept(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var req struct {
		Name      string `json:"name"`
		ManagerID string `json:"manager_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	dept, err := s.deptSvc.Get(r.Context(), id, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// SECURITY: verify dept's parent org belongs to caller's tenant (fail-closed)
	if tid, ok := s.requireTenant(w, r); !ok {
		return
	} else {
		parentOrg, err := s.orgSvc.Get(r.Context(), dept.OrgID, s.tenantPtr(r))
		if err != nil || parentOrg.TenantID != tid {
			writeJSONError(w, http.StatusNotFound, "department not found")
			return
		}
	}
	if req.Name != "" {
		// (#785 V2 R32) same VARCHAR(200) family as V1.
		if len(req.Name) > 200 {
			writeJSONError(w, http.StatusBadRequest, "name too long (max 200)")
			return
		}
		dept.Name = req.Name
	}
	if req.ManagerID != "" {
		mid, err := uuid.Parse(req.ManagerID)
		if err != nil {
			// (#785 V2 R32) malformed manager_id used to be silently
			// swallowed: 200 returned, manager unchanged - the caller
			// believed the reassignment succeeded.
			writeJSONError(w, http.StatusBadRequest, "invalid manager_id")
			return
		}
		dept.ManagerID = &mid
	}
	updated, err := s.deptSvc.Update(r.Context(), dept, s.getTenantID(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deptToJSON(updated))
}

func (s *HTTPServer) updateTeam(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	// SECURITY: verify team's parent org belongs to caller's tenant (same as GET/DELETE)
	team, err := s.teamSvc.Get(r.Context(), id, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if tid, ok := s.requireTenant(w, r); !ok {
		return
	} else {
		parentOrg, err := s.orgSvc.Get(r.Context(), team.OrgID, s.tenantPtr(r))
		if err != nil || parentOrg.TenantID != tid {
			writeJSONError(w, http.StatusNotFound, "team not found")
			return
		}
	}
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// (#689 R66) conditional caps: partial updates keep omitted fields.
	if req.Name != "" && len(req.Name) > 100 {
		writeJSONError(w, http.StatusBadRequest, "name exceeds 100 characters")
		return
	}
	if len(req.Description) > 4096 {
		writeJSONError(w, http.StatusBadRequest, "description exceeds 4096 characters")
		return
	}
	if req.Name != "" {
		team.Name = req.Name
	}
	if req.Description != "" {
		team.Description = req.Description
	}
	updated, err := s.teamSvc.Update(r.Context(), team, s.getTenantID(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, teamToJSON(updated))
}

func membershipToJSON(m *domain.Membership) map[string]any {
	result := map[string]any{
		"id":        m.ID.String(),
		"user_id":   m.UserID.String(),
		"tenant_id": m.TenantID.String(),
		"org_id":    m.OrgID.String(),
		"status":    string(m.Status),
		"title":     m.Title,
	}
	if m.DeptID != nil {
		result["dept_id"] = m.DeptID.String()
	}
	if m.TeamID != nil {
		result["team_id"] = m.TeamID.String()
	}
	return result
}

// ===== JSON converters =====

// parsePageParams (#709 R72) reads ?page/?limit with defaults and the
// service-side 200 clamp; invalid values fall back to defaults.
func parsePageParams(r *http.Request, defLimit int) (int, int) {
	page, limit := 1, defLimit
	if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && v >= 1 {
		page = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v >= 1 {
		if v > 200 {
			v = 200 // MembershipService clamp
		}
		limit = v
	}
	return page, limit
}

func orgToJSON(o *domain.Organization) map[string]any {
	m := map[string]any{
		"id":        o.ID.String(),
		"tenant_id": o.TenantID.String(),
		"name":      o.Name,
		"path":      o.Path,
	}
	if o.ParentID != nil {
		m["parent_id"] = o.ParentID.String()
	}
	return m
}

func deptToJSON(d *domain.Department) map[string]any {
	m := map[string]any{
		"id":     d.ID.String(),
		"org_id": d.OrgID.String(),
		"name":   d.Name,
		"path":   d.Path,
	}
	if d.ParentID != nil {
		m["parent_id"] = d.ParentID.String()
	}
	if d.ManagerID != nil {
		m["manager_id"] = d.ManagerID.String()
	}
	return m
}

func teamToJSON(t *domain.Team) map[string]any {
	return map[string]any{
		"id":          t.ID.String(),
		"org_id":      t.OrgID.String(),
		"name":        t.Name,
		"description": t.Description,
		"created_by":  t.CreatedBy.String(),
	}
}

// ===== Org Role Assignment (in-memory) =====
//
// POST   /api/v1/orgs/{id}/roles        — assign role to org
// GET    /api/v1/orgs/{id}/roles        — list org roles
// DELETE /api/v1/orgs/{id}/roles/{roleId} — remove role from org

var orgRoles = struct {
	sync.RWMutex
	data map[uuid.UUID][]string // orgID -> []roleID
}{data: make(map[uuid.UUID][]string)}

func (s *HTTPServer) handleOrgRoles(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	// SECURITY (R20 P1): Verify org belongs to caller's tenant.
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		// (#214 R84 follow-up, sa-59) role assignment is a privilege mutation
		if !s.requireOrgAdmin(w, r) {
			return
		}
		var req struct {
			RoleID string `json:"role_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.RoleID == "" {
			writeJSONError(w, http.StatusBadRequest, "role_id is required")
			return
		}
		// (#657 R53) shape check + cap: role_id was accepted as any non-empty
		// string (role-id-shaped garbage minted live entries GET echoes
		// back) and the per-org slice grew without bound (O(n) dedup scan
		// per POST). Sibling path params all parse; values here must be a
		// uuid or a rbac-style slug, bounded length.
		if len(req.RoleID) > 128 || !isValidRoleID(req.RoleID) {
			writeJSONError(w, http.StatusBadRequest, "role_id must be a UUID or a permission-slug (letters, digits, ., _, -, :)")
			return
		}

		orgRoles.Lock()
		// Check for duplicate
		for _, existing := range orgRoles.data[orgID] {
			if existing == req.RoleID {
				orgRoles.Unlock()
				writeJSONError(w, http.StatusConflict, "role already assigned to this organization")
				return
			}
		}
		if len(orgRoles.data[orgID]) >= 1000 { // (#657 R53) cap like roleRequestStore
			orgRoles.Unlock()
			writeJSONError(w, http.StatusBadRequest, "organization role list is full (max 1000)")
			return
		}
		orgRoles.data[orgID] = append(orgRoles.data[orgID], req.RoleID)
		orgRoles.Unlock()

		writeJSON(w, http.StatusCreated, map[string]any{
			"status":  "assigned",
			"role_id": req.RoleID,
			"org_id":  orgID.String(),
		})

	case http.MethodGet:
		// (#100 R43) Copy INSIDE the RLock: the previous capture-unlock-copy
		// read the backing array with no lock held while DELETE shifts it
		// in place under the write lock.
		orgRoles.RLock()
		roleIDs := orgRoles.data[orgID]
		result := make([]string, len(roleIDs))
		copy(result, roleIDs)
		orgRoles.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"org_id": orgID.String(),
			"roles":  result,
			"count":  len(result),
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *HTTPServer) handleOrgRoleByID(w http.ResponseWriter, r *http.Request, orgID uuid.UUID, roleIDStr string) {
	// SECURITY (R20 P1): Verify org belongs to caller's tenant.
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	// (#214 R84 follow-up, sa-59) role removal is a privilege mutation
	if !s.requireOrgAdmin(w, r) {
		return
	}
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	orgRoles.Lock()
	roles := orgRoles.data[orgID]
	found := false
	for i, rid := range roles {
		if rid == roleIDStr {
			orgRoles.data[orgID] = append(roles[:i], roles[i+1:]...)
			found = true
			break
		}
	}
	orgRoles.Unlock()

	if !found {
		writeJSONError(w, http.StatusNotFound, "role not assigned to this organization")
		return
	}

	// (#696 R68) DELETE-family canon: the four sibling org-scope deletions
	// (org/dept/team/role-binding) return 204; this face returned 200+body,
	// forcing clients to branch (sa-22 F1). No console consumer reads the
	// body (verified) - align to 204.
	w.WriteHeader(http.StatusNoContent)
}

// handleOrgMemberByID handles DELETE /api/v1/orgs/{id}/members/{userId}
func (s *HTTPServer) handleOrgMemberByID(w http.ResponseWriter, r *http.Request, orgID uuid.UUID, userIDStr string) {
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#214 R84) membership mutation is an admin operation
	if !s.requireOrgAdmin(w, r) {
		return
	}

	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// SECURITY: use gateway-validated X-Tenant-ID header.
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}

	// Find and remove the membership (#913 R43): page through members
	// instead of trusting the first 500 - with >500 members the target
	// could sit on a later page and the delete silently no-op'd to a 404.
	const memberPageSize = 500
	for page := 1; ; page++ {
		members, err := s.memberSvc.List(r.Context(), repository.ListMembersFilter{
			TenantID: tenantID, OrgID: &orgID,
		}, page, memberPageSize)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		for _, m := range members {
			if m.UserID == userID {
				if err := s.memberSvc.Remove(r.Context(), m.ID, tenantID); err != nil {
					writeServiceError(w, err)
					return
				}
				// (#696 R68) DELETE-family canon: 204 like the four siblings.
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if len(members) < memberPageSize {
			break
		}
	}

	writeJSONError(w, http.StatusNotFound, "member not found in this organization")
}

// GET /api/v1/orgs/{id}/stats — returns org statistics
func (s *HTTPServer) handleOrgStats(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: use gateway-validated X-Tenant-ID header.
	tenantID, ok := s.requireTenant(w, r)
	if !ok {
		return
	}
	_ = tenantID // used below

	// Get org — with tenant-ownership check (R13: cross-tenant org
	// metadata leak through stats)
	org, err := s.orgSvc.Get(r.Context(), orgID, s.tenantPtr(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if org.TenantID != tenantID {
		writeJSONError(w, http.StatusNotFound, "organization not found")
		return
	}

	// Count members - (#816 R44) one COUNT replaces the #694 R67 page loop
	// (which paged the full membership list just to len() it).
	memberCount, err := s.memberSvc.CountByOrg(r.Context(), tenantID, orgID)
	if err != nil {
		// (#622 R42) error must not fabricate a count.
		writeJSONError(w, http.StatusInternalServerError, "failed to count members")
		return
	}

	// Count child orgs - (#816 R44) the page loop pulled the ENTIRE tenant
	// org table (all columns) and filtered by ParentID in Go: 10k orgs meant
	// 50 serial round trips per stats request. One COUNT with the predicate.
	childCount, err := s.orgSvc.CountChildren(r.Context(), tenantID, orgID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to count child organizations")
		return
	}

	// Get role count from in-memory store
	orgRoles.RLock()
	roleCount := len(orgRoles.data[orgID])
	orgRoles.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"org_id":          orgID.String(),
		"org_name":        org.Name,
		"member_count":    memberCount,
		"child_org_count": childCount,
		"role_count":      roleCount,
		"path":            org.Path,
		"parent_id":       org.ParentID,
	})
}

// POST /api/v1/orgs/{id}/members/bulk — bulk add members
func (s *HTTPServer) handleBulkAddMembers(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#214 R84) bulk membership mutation is an admin operation
	if !s.requireOrgAdmin(w, r) {
		return
	}

	// SECURITY: verify org belongs to caller's tenant
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}

	var req struct {
		UserIDs []string `json:"user_ids"`
		Role    string   `json:"role"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.UserIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "user_ids is required")
		return
	}
	// (#494 R282) array cap: 1MB of UUIDs ≈ 26k sequential per-element DB
	// inserts in one request. Mirror the policy bulk cap (http.go:721).
	if len(req.UserIDs) > 1000 {
		writeJSONError(w, http.StatusBadRequest, "user_ids limited to 1000 items")
		return
	}

	// SECURITY: use verified tenant from header, not from request body
	tenantID := s.getTenantID(r)
	if req.Role == "" {
		req.Role = "member"
	}
	// (#785 V-completeness R32) req.Role is stored as Membership.Title
	// (VARCHAR(100)) - same overflow family, and per-row "import failed"
	// instead of a clean 400.
	if len(req.Role) > 100 {
		writeJSONError(w, http.StatusBadRequest, "role/title too long (max 100)")
		return
	}

	added := 0
	errors := []map[string]any{}
	for _, uidStr := range req.UserIDs {
		uid, err := uuid.Parse(uidStr)
		if err != nil {
			errors = append(errors, map[string]any{"user_id": uidStr, "error": "invalid UUID"})
			continue
		}
		membership := &domain.Membership{
			ID:       uuid.New(),
			TenantID: tenantID,
			OrgID:    orgID,
			UserID:   uid,
			Title:    req.Role,
			Status:   domain.MembershipActive,
		}
		if _, err := s.memberSvc.Invite(r.Context(), membership); err != nil {
			// (#984 R67) per-row root cause was discarded with no server-side
			// trace for wholesale import failure.
			slog.Warn("org member import: invite failed", "org_id", orgID, "user_id", uidStr, "error", err)
			errors = append(errors, map[string]any{"user_id": uidStr, "error": "import failed"})
			continue
		}
		added++
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":          "completed",
		"added":           added,
		"failed":          len(errors),
		"errors":          errors,
		"total_requested": len(req.UserIDs),
	})
}

// POST /api/v1/orgs/{id}/members/bulk-remove — bulk remove members
func (s *HTTPServer) handleBulkRemoveMembers(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		TenantID string   `json:"tenant_id"`
		UserIDs  []string `json:"user_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.UserIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "user_ids is required")
		return
	}
	// (#835 R55) mirror the bulk-add array cap (http.go:1468, #494 R282):
	// unbounded UUID arrays fed an ANY() round-trip verbatim.
	if len(req.UserIDs) > 1000 {
		writeJSONError(w, http.StatusBadRequest, "user_ids limited to 1000 items")
		return
	}

	// (#214 R84) bulk membership mutation is an admin operation
	if !s.requireOrgAdmin(w, r) {
		return
	}

	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	tenantID := s.getTenantID(r)

	// (#835 R55) per-item contract mirror of bulk-add: invalid UUIDs and
	// non-members are reported in the errors array instead of being silently
	// skipped. Membership is verified in ONE tenant+org scoped round-trip
	// (user_id = ANY($n)) - the old match against a single List page
	// silently no-opped every member past the service pageSize clamp and
	// the #835 >1000-member truncation.
	parsed := make([]uuid.UUID, 0, len(req.UserIDs))
	errList := []map[string]any{}
	for _, uidStr := range req.UserIDs {
		uid, err := uuid.Parse(uidStr)
		if err != nil {
			errList = append(errList, map[string]any{"user_id": uidStr, "error": "invalid UUID"})
			continue
		}
		parsed = append(parsed, uid)
	}

	matchedUserIDs, err := s.memberSvc.MatchMemberUserIDs(r.Context(), tenantID, orgID, parsed)
	if err != nil {
		// (#622 R42) error was dropped: bulk-remove matched fabricated empty on store fault.
		writeJSONError(w, http.StatusInternalServerError, "failed to load members")
		return
	}
	matchedSet := make(map[uuid.UUID]bool, len(matchedUserIDs))
	for _, uid := range matchedUserIDs {
		matchedSet[uid] = true
	}
	toRemove := make([]uuid.UUID, 0, len(matchedUserIDs))
	for _, uid := range parsed {
		if matchedSet[uid] {
			toRemove = append(toRemove, uid)
		} else {
			errList = append(errList, map[string]any{"user_id": uid.String(), "error": "not a member"})
		}
	}

	// (#482(B) R273) single round-trip batch UPDATE for all matched users.
	removed, err := s.memberSvc.RemoveByOrgUserIDs(r.Context(), tenantID, orgID, toRemove)
	if err != nil {
		// (#549 V4 R316) the wholesale repo failure used to be swallowed
		// (`removed, _ :=`) and still answered 200 "completed".
		writeJSONError(w, http.StatusInternalServerError, "bulk remove failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "completed",
		"removed":         removed,
		"failed":          len(errList),
		"errors":          errList,
		"total_requested": len(req.UserIDs),
	})
}

// ===== Org Role Inheritance =====
//
// POST /api/v1/orgs/{id}/inherit/{parentId} — set parent org for role inheritance
// GET  /api/v1/orgs/{id}/inherit  — get inheritance config

var orgInheritance = struct {
	sync.RWMutex
	data map[uuid.UUID]uuid.UUID // childOrgID -> parentOrgID
}{data: make(map[uuid.UUID]uuid.UUID)}

func (s *HTTPServer) handleOrgInherit(w http.ResponseWriter, r *http.Request, orgID uuid.UUID, parentIDStr string) {
	// SECURITY: verify caller's tenant before allowing inheritance modification.
	if _, ok := s.requireTenant(w, r); !ok {
		return
	}
	// (#214 R84) inheritance rewrite is a structural admin operation
	if !s.requireOrgAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		parentID, err := uuid.Parse(parentIDStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid parent org ID")
			return
		}
		if parentID == orgID {
			writeJSONError(w, http.StatusBadRequest, "cannot inherit from self")
			return
		}

		// Set inheritance — both orgs must belong to the caller's tenant
		// (R13: cross-tenant role grafting via unverified parentID)
		if !s.checkOrgOwnership(w, r, orgID) || !s.checkOrgOwnership(w, r, parentID) {
			return
		}
		// (#100 R43) Cycle check + write in ONE critical section: the
		// previous RLock check -> I/O -> separate Lock write was a TOCTOU -
		// two concurrent opposite-direction posts (X->Y, Y->X) both passed
		// and created a 2-node cycle. The ownership I/O above does not read
		// this map, so it stays outside the lock.
		orgInheritance.Lock()
		visited := map[uuid.UUID]bool{orgID: true}
		cur := parentID
		for i := 0; i < 100; i++ {
			if visited[cur] {
				orgInheritance.Unlock()
				writeJSONError(w, http.StatusBadRequest, "inheritance cycle detected")
				return
			}
			visited[cur] = true
			next, ok := orgInheritance.data[cur]
			if !ok {
				break
			}
			cur = next
		}
		orgInheritance.data[orgID] = parentID
		orgInheritance.Unlock()

		// Merge parent roles into child
		orgRoles.Lock()
		childRoles := orgRoles.data[orgID]
		parentRoles := orgRoles.data[parentID]
		for _, prid := range parentRoles {
			found := false
			for _, crid := range childRoles {
				if crid == prid {
					found = true
					break
				}
			}
			if !found {
				childRoles = append(childRoles, prid)
			}
		}
		orgRoles.data[orgID] = childRoles
		orgRoles.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "inheriting",
			"org_id":       orgID.String(),
			"parent_id":    parentID.String(),
			"merged_roles": len(parentRoles),
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// ===== Membership CSV Import/Export =====
//
// POST /api/v1/orgs/{id}/members/import  — bulk import from CSV
// GET  /api/v1/orgs/{id}/members/export  — export as CSV or JSON

func (s *HTTPServer) handleMemberImport(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#214 R84) bulk membership mutation is an admin operation
	if !s.requireOrgAdmin(w, r) {
		return
	}

	// SECURITY: verify org belongs to caller's tenant + use verified tenant ID
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	tenantID := s.getTenantID(r)

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20)) // (#785 V-completeness R32) CSV import had no body cap (siblings all 1MB; CSV gets 2MB for headers)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	reader := csv.NewReader(strings.NewReader(string(body)))
	records, err := reader.ReadAll()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to parse CSV")
		return
	}

	if len(records) == 0 {
		writeJSONError(w, http.StatusBadRequest, "CSV is empty")
		return
	}

	// First row is header: user_id, title (optional), dept_id (optional), team_id (optional)
	header := records[0]
	headerMap := make(map[string]int)
	for i, col := range header {
		headerMap[strings.ToLower(strings.TrimSpace(col))] = i
	}

	userIdx, hasUser := headerMap["user_id"]
	if !hasUser {
		writeJSONError(w, http.StatusBadRequest, "CSV must have a user_id column")
		return
	}

	titleIdx, hasTitle := headerMap["title"]
	_ = hasTitle

	imported := 0
	var importErrors []map[string]any
	for lineNo, record := range records[1:] {
		if len(record) <= userIdx {
			importErrors = append(importErrors, map[string]any{"line": lineNo + 2, "error": "missing user_id"})
			continue
		}
		uidStr := strings.TrimSpace(record[userIdx])
		if uidStr == "" {
			continue
		}
		uid, err := uuid.Parse(uidStr)
		if err != nil {
			importErrors = append(importErrors, map[string]any{"line": lineNo + 2, "user_id": uidStr, "error": "invalid UUID"})
			continue
		}
		title := "member"
		if hasTitle && titleIdx < len(record) {
			t := strings.TrimSpace(record[titleIdx])
			if t != "" {
				title = t
			}
		}
		if len(title) > 100 { // (#785 V-completeness R32) VARCHAR(100)
			importErrors = append(importErrors, map[string]any{"line": lineNo + 2, "user_id": uidStr, "error": "title too long (max 100)"})
			continue
		}
		membership := &domain.Membership{
			ID:       uuid.New(),
			TenantID: tenantID,
			OrgID:    orgID,
			UserID:   uid,
			Title:    title,
			Status:   domain.MembershipActive,
		}
		if _, err := s.memberSvc.Invite(r.Context(), membership); err != nil {
			importErrors = append(importErrors, map[string]any{"line": lineNo + 2, "user_id": uidStr, "error": "import failed"})
			continue
		}
		imported++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "completed",
		"imported": imported,
		"failed":   len(importErrors),
		"errors":   importErrors,
		"total":    len(records) - 1,
	})
}

func (s *HTTPServer) handleMemberExport(w http.ResponseWriter, r *http.Request, orgID uuid.UUID) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#596 C1 R32) whitelist, not silent-degrade-to-CSV: 'JSON' (uppercase),
	// typos, or garbage used to serve a CSV attachment with 200 - a client
	// expecting JSON silently got a file download. Canon: audit http.go
	// export format whitelist. Validated before the ownership gate because
	// it is pure input validation (reveals nothing about the org).
	if format := r.URL.Query().Get("format"); format != "" && format != "csv" && format != "json" {
		writeJSONError(w, http.StatusBadRequest, "format must be csv or json")
		return
	}

	// SECURITY: verify org belongs to caller's tenant + use verified tenant ID
	if !s.checkOrgOwnership(w, r, orgID) {
		return
	}
	tenantID := s.getTenantID(r)

	members, err := s.memberSvc.List(r.Context(), repository.ListMembersFilter{
		TenantID: tenantID, OrgID: &orgID,
	}, 1, 10000)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	format := r.URL.Query().Get("format")
	if format == "" {
		format = "csv"
	}

	if format == "json" {
		result := make([]map[string]any, len(members))
		for i, m := range members {
			result[i] = membershipToJSON(m)
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": result})
		return
	}

	// CSV export
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="org-%s-members.csv"`, orgID.String()))
	writer := csv.NewWriter(w)
	writer.Write([]string{"user_id", "tenant_id", "org_id", "title", "status"})
	for _, m := range members {
		writer.Write([]string{
			m.UserID.String(),
			m.TenantID.String(),
			m.OrgID.String(),
			m.Title,
			string(m.Status),
		})
	}
	writer.Flush()
}

// ===== Helpers =====

func writeJSON(w http.ResponseWriter, status int, data any) {
	httputil.WriteJSON(w, status, data)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	errors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

func writeServiceError(w http.ResponseWriter, err error) {
	// (#907 R39) responses stay sanitized (WriteAPIError flattens unknown
	// errors to "internal server error"), so for ErrInternal this log is the
	// only place the DB failure cause (constraint/deadlock/connection)
	// survives. Business 4xx paths stay quiet.
	if ge, ok := errors.AsGGIDError(err); !ok || ge.Code == errors.ErrInternal {
		log.Printf("org: service error: %v", err)
	}
	errors.WriteAPIError(w, err, "")
}

// httpStatusToCode maps an HTTP status code to a GGID error code string.
func httpStatusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return string(errors.ErrInvalidArgument)
	case http.StatusUnauthorized:
		return string(errors.ErrUnauthenticated)
	case http.StatusForbidden:
		return string(errors.ErrPermissionDenied)
	case http.StatusNotFound:
		return string(errors.ErrNotFound)
	case http.StatusConflict:
		return string(errors.ErrAlreadyExists)
	case http.StatusTooManyRequests:
		return string(errors.ErrResourceExhausted)
	default:
		return string(errors.ErrInternal)
	}
}

// isValidRoleID (#657 R53) accepts a UUID or an rbac-style permission slug
// (letters, digits, dot, underscore, dash, colon) - rejects path fragments,
// SQL metacharacters, and whitespace.
func isValidRoleID(s string) bool {
	if _, err := uuid.Parse(s); err == nil {
		return true
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == ':':
		default:
			return false
		}
	}
	return len(s) > 0
}
