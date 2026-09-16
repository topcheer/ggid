// Package rbac provides the system-level permission definitions for GGID.
//
// System permissions are code-defined and immutable. They are synced to the
// database on service startup via EnsureSystemPermissions(). New permissions
// are added with each release; existing ones are never modified or deleted
// from code (backward compatibility). Custom (user-created) permissions have
// system_perm=false and can be freely edited/deleted.
package rbac

import (
	"context"
	"strings"

	"log/slog"
)

// SystemPermission defines an immutable, code-defined permission.
type SystemPermission struct {
	Key         string `json:"key"`         // e.g. "users:read:tenant"
	Name        string `json:"name"`        // e.g. "View Tenant Users"
	Description string `json:"description"` // human-readable
	Resource    string `json:"resource"`    // e.g. "users"
	Action      string `json:"action"`      // read, create, update, delete, assign_role, etc.
	Scope       string `json:"scope"`       // all, tenant, own, department
	Level       string `json:"level"`       // "instance" or "tenant" — controls visibility
}

// Permission levels
const (
	// LevelInstance: platform-level permissions (tenant management, system admin).
	// Only instance admin can see/assign these. Tenant admin CANNOT see them.
	LevelInstance = "instance"

	// LevelTenant: tenant-scoped permissions (users, roles, OAuth clients, etc.).
	// Instance admin can see but focuses on tenant management.
	// Tenant admin can see and assign within their tenant.
	LevelTenant = "tenant"
)

// scope levels for hierarchy checking: all > tenant > department > own
var scopeOrder = map[string]int{
	"all":        4,
	"tenant":     3,
	"department": 2,
	"own":        1,
}

// ScopeCovers returns true if the granted scope is broader or equal to required.
// e.g. "all" covers "tenant" and "own"; "tenant" covers "own".
func ScopeCovers(granted, required string) bool {
	if granted == required {
		return true
	}
	return scopeOrder[granted] >= scopeOrder[required]
}

// HasPermission checks if the user's permission list satisfies the required
// resource:action:scope. Uses scope hierarchy: broader scope covers narrower.
func HasPermission(userPerms []string, resource, action, scope string) bool {
	for _, p := range userPerms {
		// SECURITY: Only accept "platform:admin" for admin bypass.
		// Do NOT accept bare "admin" — tenant admins could create
		// a permission named "admin" to trigger global bypass.
		if p == "platform:admin" {
			return true
		}
		// Parse "resource:action:scope"
		parts := strings.SplitN(p, ":", 3)
		var pr, pa, ps string
		if len(parts) >= 3 {
			pr, pa, ps = parts[0], parts[1], parts[2]
		} else if len(parts) == 2 {
			pr, pa = parts[0], parts[1]
			ps = "tenant"
		} else {
			continue
		}
		if pr == resource && pa == action && ScopeCovers(ps, scope) {
			return true
		}
	}
	return false
}

// SystemPermissions is the complete list of code-defined permissions.
// Each Console release updates this list. EnsureSystemPermissions() syncs to DB.
var SystemPermissions = []SystemPermission{
	// ═══════════════════════════════════════════
	// USERS
	// ═══════════════════════════════════════════
	{"users:read:all", "View All Users", "View users across all tenants", "users", "read", "all", LevelTenant},
	{"users:read:tenant", "View Tenant Users", "View users within own tenant", "users", "read", "tenant", LevelTenant},
	{"users:read:own", "View Own Profile", "View own user profile only", "users", "read", "own", LevelTenant},
	{"users:create:tenant", "Create Users", "Create new users in own tenant", "users", "create", "tenant", LevelTenant},
	{"users:update:all", "Update All Users", "Edit any user's profile", "users", "update", "all", LevelTenant},
	{"users:update:tenant", "Update Tenant Users", "Edit users within own tenant", "users", "update", "tenant", LevelTenant},
	{"users:update:own", "Update Own Profile", "Edit own profile only", "users", "update", "own", LevelTenant},
	{"users:delete:tenant", "Delete Users", "Soft-delete users in own tenant", "users", "delete", "tenant", LevelTenant},
	{"users:reset_password:tenant", "Reset User Passwords", "Reset passwords for tenant users", "users", "reset_password", "tenant", LevelTenant},
	{"users:assign_role:tenant", "Assign Roles", "Assign/revoke roles to users", "users", "assign_role", "tenant", LevelTenant},
	{"users:import:tenant", "Import Users", "Bulk import users via CSV", "users", "import", "tenant", LevelTenant},
	{"users:export:tenant", "Export Users", "Export user data", "users", "export", "tenant", LevelTenant},
	{"users:freeze:tenant", "Freeze Users", "Emergency freeze/unfreeze user accounts", "users", "freeze", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// ROLES
	// ═══════════════════════════════════════════
	{"roles:read:tenant", "View Roles", "View roles and permissions", "roles", "read", "tenant", LevelTenant},
	{"roles:create:tenant", "Create Roles", "Create new custom roles", "roles", "create", "tenant", LevelTenant},
	{"roles:update:tenant", "Update Roles", "Edit role permissions", "roles", "update", "tenant", LevelTenant},
	{"roles:delete:tenant", "Delete Roles", "Delete custom roles", "roles", "delete", "tenant", LevelTenant},
	{"roles:assign:tenant", "Assign Roles to Users", "Assign roles to users", "roles", "assign", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// OAUTH CLIENTS
	// ═══════════════════════════════════════════
	{"oauth_clients:read:tenant", "View OAuth Clients", "View registered OAuth/OIDC clients", "oauth_clients", "read", "tenant", LevelTenant},
	{"oauth_clients:create:tenant", "Create OAuth Clients", "Register new OAuth clients", "oauth_clients", "create", "tenant", LevelTenant},
	{"oauth_clients:update:tenant", "Update OAuth Clients", "Edit client config (redirect URIs, grants)", "oauth_clients", "update", "tenant", LevelTenant},
	{"oauth_clients:delete:tenant", "Delete OAuth Clients", "Remove OAuth client registrations", "oauth_clients", "delete", "tenant", LevelTenant},
	{"oauth_clients:rotate_secret:tenant", "Rotate Client Secret", "Generate new client secret", "oauth_clients", "rotate_secret", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// ORGANIZATIONS
	// ═══════════════════════════════════════════
	{"orgs:read:tenant", "View Organizations", "View org structure (departments, teams)", "orgs", "read", "tenant", LevelTenant},
	{"orgs:create:tenant", "Create Organizations", "Create departments and teams", "orgs", "create", "tenant", LevelTenant},
	{"orgs:update:tenant", "Update Organizations", "Edit org structure", "orgs", "update", "tenant", LevelTenant},
	{"orgs:delete:tenant", "Delete Organizations", "Remove departments/teams", "orgs", "delete", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// POLICIES (Conditional Access)
	// ═══════════════════════════════════════════
	{"policies:read:tenant", "View Policies", "View conditional access policies", "policies", "read", "tenant", LevelTenant},
	{"policies:create:tenant", "Create Policies", "Create new CAE policies", "policies", "create", "tenant", LevelTenant},
	{"policies:update:tenant", "Update Policies", "Edit CAE policy conditions", "policies", "update", "tenant", LevelTenant},
	{"policies:delete:tenant", "Delete Policies", "Remove CAE policies", "policies", "delete", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// AUDIT
	// ═══════════════════════════════════════════
	{"audit:read:tenant", "View Audit Logs", "View audit events and logs", "audit", "read", "tenant", LevelTenant},
	{"audit:export:tenant", "Export Audit Data", "Export audit logs (CSV/JSON)", "audit", "export", "tenant", LevelTenant},
	{"audit:read_integrity:tenant", "View Audit Integrity", "Check hash chain integrity", "audit", "read_integrity", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// WEBHOOKS
	// ═══════════════════════════════════════════
	{"webhooks:read:tenant", "View Webhooks", "View webhook configurations", "webhooks", "read", "tenant", LevelTenant},
	{"webhooks:create:tenant", "Create Webhooks", "Register new webhook endpoints", "webhooks", "create", "tenant", LevelTenant},
	{"webhooks:update:tenant", "Update Webhooks", "Edit webhook config", "webhooks", "update", "tenant", LevelTenant},
	{"webhooks:delete:tenant", "Delete Webhooks", "Remove webhook endpoints", "webhooks", "delete", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// API KEYS
	// ═══════════════════════════════════════════
	{"api_keys:read:tenant", "View API Keys", "View API key configurations", "api_keys", "read", "tenant", LevelTenant},
	{"api_keys:create:tenant", "Create API Keys", "Generate new API keys", "api_keys", "create", "tenant", LevelTenant},
	{"api_keys:delete:tenant", "Revoke API Keys", "Revoke API keys", "api_keys", "delete", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// SECURITY
	// ═══════════════════════════════════════════
	{"security:read:tenant", "View Security Dashboard", "View security posture, risk scores, CAE monitor", "security", "read", "tenant", LevelTenant},
	{"security:update:tenant", "Configure Security", "Edit security policies, MFA enforcement", "security", "update", "tenant", LevelTenant},
	// (#444 R233) was security:posture:read:tenant - a 4-segment key that the
	// 3-segment SplitN parser could never match (scope became "read:tenant").
	{"security:posture:tenant", "View Security Posture", "View zero-trust posture scores", "security", "posture", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// SETTINGS
	// ═══════════════════════════════════════════
	{"settings:read:tenant", "View Settings", "View system settings", "settings", "read", "tenant", LevelTenant},
	{"settings:update:tenant", "Update Settings", "Edit system settings (branding, password policy)", "settings", "update", "tenant", LevelTenant},
	// (#444 R233) was settings:feature_flags:write:tenant - same 4-segment
	// parser mismatch; the action IS feature_flags (a sub-resource verb).
	{"settings:feature_flags:tenant", "Manage Feature Flags", "Enable/disable feature flags", "settings", "feature_flags", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// IDENTITY (Dashboard, SCIM, LDAP)
	// ═══════════════════════════════════════════
	{"identity:read:tenant", "View Identity Dashboard", "View identity metrics and joiner dashboard", "identity", "read", "tenant", LevelTenant},
	{"identity:write:tenant", "Manage Identity", "Import users, manage attribute mappings", "identity", "write", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// TENANTS (Platform Admin only)
	// ═══════════════════════════════════════════
	{"tenants:read:all", "View Tenants", "View all tenants (platform)", "tenants", "read", "all", LevelInstance},
	{"tenants:create:all", "Create Tenants", "Create new tenants (platform)", "tenants", "create", "all", LevelInstance},
	{"tenants:update:all", "Update Tenants", "Edit tenant config (platform)", "tenants", "update", "all", LevelInstance},
	{"tenants:delete:all", "Delete Tenants", "Remove tenants (platform)", "tenants", "delete", "all", LevelInstance},
	{"tenants:suspend:all", "Suspend Tenants", "Suspend/activate tenants (platform)", "tenants", "suspend", "all", LevelInstance},

	// ═══════════════════════════════════════════
	// SYSTEM ADMIN
	// ═══════════════════════════════════════════
	// (#444 R233) the old description promised "bypass all checks", but the
	// ONLY bypass literal is the platform:admin ROLE key - this permission is
	// an aggregate marker, not a god-key.
	{"system:admin", "System Admin", "Full system access (aggregate of system:* permissions; NOT a check bypass)", "system", "admin", "all", LevelInstance},
	{"system:read:all", "View System Status", "View system health and configuration", "system", "read", "all", LevelInstance},
	{"system:impersonate:tenant", "Impersonate Users", "Impersonate other users for support", "system", "impersonate", "tenant", LevelInstance},
	{"system:key_rotation:tenant", "Manage Key Rotation", "Manage signing key rotation", "system", "key_rotation", "tenant", LevelInstance},
	{"system:secrets:tenant", "Manage Secrets", "View/manage system secrets", "system", "secrets", "tenant", LevelInstance},
	{"system:backup:tenant", "Manage Backups", "Manage system backups", "system", "backup", "tenant", LevelInstance},

	// ═══════════════════════════════════════════
	// DASHBOARD (self-service)
	// ═══════════════════════════════════════════
	{"dashboard:read:all", "View Dashboard", "View main dashboard", "dashboard", "read", "all", LevelTenant},

	// ═══════════════════════════════════════════
	// SESSIONS
	// ═══════════════════════════════════════════
	{"sessions:read:own", "View Own Sessions", "View own active sessions", "sessions", "read", "own", LevelTenant},
	{"sessions:revoke:own", "Revoke Own Sessions", "Revoke own sessions", "sessions", "revoke", "own", LevelTenant},
	{"sessions:read:tenant", "View All Sessions", "View sessions for all tenant users", "sessions", "read", "tenant", LevelTenant},
	{"sessions:revoke:tenant", "Revoke User Sessions", "Force-revoke sessions of other users", "sessions", "revoke", "tenant", LevelTenant},

	// ═══════════════════════════════════════════
	// WEBAUTHN / PASSKEY (self-service)
	// ═══════════════════════════════════════════
	{"webauthn:manage:own", "Manage Own Passkeys", "Register/delete own passkeys", "webauthn", "manage", "own", LevelTenant},

	// ═══════════════════════════════════════════
	// ACCESS REVIEWS
	// ═══════════════════════════════════════════
	{"access_reviews:read:tenant", "View Access Reviews", "View access review schedules and results", "access_reviews", "read", "tenant", LevelTenant},
	{"access_reviews:approve:tenant", "Approve Access Reviews", "Approve/reject access review findings", "access_reviews", "approve", "tenant", LevelTenant},
}

// EnsureSystemPermissions syncs system permissions to the database.
// - Inserts new permissions (added in this release)
// - Marks them as system_perm=true (immutable)
// - Does NOT delete permissions removed from code (backward compat)
// - Does NOT modify existing permission keys (only adds new ones)
func EnsureSystemPermissions(ctx context.Context, pool PoolExecutor) error {
	if pool == nil {
		slog.Warn("EnsureSystemPermissions: pool is nil, skipping")
		return nil
	}

	// Batch UPSERT using UNNEST - single round-trip instead of N per-permission queries.
	keys := make([]string, len(SystemPermissions))
	names := make([]string, len(SystemPermissions))
	resources := make([]string, len(SystemPermissions))
	actions := make([]string, len(SystemPermissions))
	descs := make([]string, len(SystemPermissions))
	levels := make([]string, len(SystemPermissions))
	for i, sp := range SystemPermissions {
		keys[i] = sp.Key
		names[i] = sp.Name
		resources[i] = sp.Resource
		actions[i] = sp.Action + ":" + sp.Scope
		descs[i] = sp.Description
		levels[i] = sp.Level
	}

	tag, err := pool.Exec(ctx, `
		INSERT INTO permissions (id, tenant_id, key, name, resource_type, action, description, system_perm, level)
		SELECT gen_random_uuid(), '00000000-0000-0000-0000-000000000000',
		       t.key, t.name, t.resource_type, t.action, t.description, true, t.level
		FROM UNNEST($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) AS t(key, name, resource_type, action, description, level)
		ON CONFLICT (key) DO UPDATE SET
			name = EXCLUDED.name,
			description = EXCLUDED.description,
			system_perm = true,
			level = EXCLUDED.level
	`, keys, names, resources, actions, descs, levels)
	if err != nil {
		slog.Error("EnsureSystemPermissions: batch upsert failed", "error", err, "count", len(SystemPermissions))
		return nil
	}
	if tag.RowsAffected() > 0 {
		slog.Info("System permissions synced", "total", len(SystemPermissions), "rows_affected", tag.RowsAffected())
	}
	return nil
}

// PoolExecutor is the minimal DB interface needed by EnsureSystemPermissions.
type PoolExecutor interface {
	Exec(ctx context.Context, sql string, args ...any) (CommandTag, error)
}

// CommandTag abstracts pgconn.CommandTag for testability.
type CommandTag interface {
	RowsAffected() int64
}

// ValidatePermissionKeys returns the subset of keys that is NOT present in
// the SystemPermissions registry (empty result = all valid). Shared seam for
// admin-facing permission writers: delegated-admin grants and consent
// siblings bind permission strings verbatim from request bodies, and without
// a registry check a tenant:admin can mint delegations carrying arbitrary
// strings like "platform:*" (#546 A2).
func ValidatePermissionKeys(keys []string) []string {
	known := make(map[string]struct{}, len(SystemPermissions))
	for _, sp := range SystemPermissions {
		known[sp.Key] = struct{}{}
	}
	var unknown []string
	for _, k := range keys {
		if _, ok := known[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	return unknown
}

// DefaultRolePermissionKeys returns the permission keys that should be assigned
// to each system role at bootstrap time. This ensures that a freshly bootstrapped
// instance has working roles with appropriate permissions without manual setup.
//
// Role hierarchy:
//   - platform:admin: ALL permissions (instance + tenant)
//   - tenant:admin:   ALL tenant-level permissions (no instance-level)
//   - tenant:auditor: Read-only tenant-level permissions
//   - user:self:      Self-service permissions only
func DefaultRolePermissionKeys() map[string][]string {
	result := make(map[string][]string)

	for _, sp := range SystemPermissions {
		// platform:admin gets everything
		result["platform:admin"] = append(result["platform:admin"], sp.Key)

		if sp.Level == LevelTenant {
			// tenant:admin gets all tenant-level permissions
			result["tenant:admin"] = append(result["tenant:admin"], sp.Key)

			// tenant:auditor gets read-only subset
			if sp.Action == "read" || sp.Action == "read_integrity" || sp.Action == "export" {
				result["tenant:auditor"] = append(result["tenant:auditor"], sp.Key)
			}
		}

		// user:self gets self-service permissions
		if sp.Scope == "own" {
			result["user:self"] = append(result["user:self"], sp.Key)
		}
	}

	return result
}
