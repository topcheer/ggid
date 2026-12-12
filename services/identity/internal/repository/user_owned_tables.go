package repository

import (
	"strings"
)

// OwnedTable describes one user-owned table that the identity service cleans
// up by hand when a user (DeleteUser / GDPR self-delete) or a whole tenant
// (tenant wipe) is removed. These tables have no ON DELETE CASCADE from
// users(id), so a missed or broken delete leaves security-relevant orphans
// (password hashes, live token rows, permission bindings) behind.
//
// HasTenantID says whether the table carries a tenant_id column. It decides
// the shape of the delete predicate:
//
//	HasTenantID=true  : DELETE FROM <t> WHERE user_id = $1 AND tenant_id = $2
//	HasTenantID=false : DELETE FROM <t> WHERE user_id = $1
//
// #HIGH-1 (pentest 2026-12-01): user_roles, password_history,
// email_verification_tokens and user_emails do NOT have a tenant_id column
// (confirmed against information_schema.columns for all 15 tables). The old
// string-only list applied `AND tenant_id = $2` to every member, so the very
// first user-scoped table (user_roles) raised SQLSTATE 42703 and aborted the
// whole transaction: DELETE /users/{id} and DELETE /tenants/{id} were broken
// for any user with a role assignment, and the 500 body echoed the table
// name. TestUserOwnedTables_SchemaGuard pins the column claims to the
// migration DDL, so a future rename/drop cannot silently re-break this.
type OwnedTable struct {
	Name        string
	HasTenantID bool
}

// DeleteByUserSQL is the per-user cleanup statement (DeleteUser, GDPR
// self-delete). Parameters: $1 = user id, $2 = tenant id (HasTenantID only).
func (t OwnedTable) DeleteByUserSQL() string {
	if t.HasTenantID {
		return "DELETE FROM " + t.Name + " WHERE user_id = $1 AND tenant_id = $2"
	}
	return "DELETE FROM " + t.Name + " WHERE user_id = $1"
}

// UserArgs returns the pgx arguments for DeleteByUserSQL. tenantID may be a
// uuid.UUID or its string form (both are accepted by pgx for a uuid column).
func (t OwnedTable) UserArgs(userID, tenantID any) []any {
	if t.HasTenantID {
		return []any{userID, tenantID}
	}
	return []any{userID}
}

// DeleteByTenantSQL is the tenant-wipe statement. Parameter: $1 = tenant id.
// For user-scoped-only tables the tenant's users are resolved through the
// users table, so the wipe MUST run these before the users rows are removed
// (tenant_handlers.go keeps the UserOwnedTables prefix ahead of `users`).
func (t OwnedTable) DeleteByTenantSQL() string {
	if t.HasTenantID {
		return "DELETE FROM " + t.Name + " WHERE tenant_id = $1::uuid"
	}
	return "DELETE FROM " + t.Name + " WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1::uuid)"
}

// UserOwnedTables is the single source of truth for user-delete cascades
// (#379 R187): repository.DeleteUser, the GDPR self-delete and the tenant
// wipe all derive their statements from it. Order matters only in the tenant
// wipe (user-scoped subselects before users are gone); DeleteUser soft-deletes
// the user row first and nothing in this list depends on it.
var UserOwnedTables = []OwnedTable{
	{Name: "credentials", HasTenantID: true},
	{Name: "passkey_credentials", HasTenantID: true},
	{Name: "user_roles", HasTenantID: false}, // 001_all_up.sql:156 - no tenant_id
	{Name: "mfa_devices", HasTenantID: true},
	{Name: "webauthn_credentials", HasTenantID: true},
	{Name: "backup_codes", HasTenantID: true}, // auth/service/backup_codes_pg.go DDL
	{Name: "sessions", HasTenantID: true},
	{Name: "refresh_tokens", HasTenantID: true},
	{Name: "oauth_authorization_codes", HasTenantID: true},
	{Name: "password_history", HasTenantID: false},          // 050:108 - no tenant_id
	{Name: "email_verification_tokens", HasTenantID: false}, // 001:345 - no tenant_id
	{Name: "user_emails", HasTenantID: false},               // 001:275 - no tenant_id (RLS via users)
	{Name: "scim_group_members", HasTenantID: true},
	{Name: "oidc_refresh_tokens", HasTenantID: true},
	{Name: "oidc_id_tokens", HasTenantID: true},
}

// UserOwnedTableNames returns the bare table names (logging / diagnostics).
func UserOwnedTableNames() []string {
	out := make([]string, 0, len(UserOwnedTables))
	for _, t := range UserOwnedTables {
		out = append(out, t.Name)
	}
	return out
}

// WipeTable is one ordered statement of the tenant-wipe tail.
type WipeTable struct {
	Name string
	SQL  string
}

// TenantWipeTables is the ordered tail of the tenant wipe (tenant_handlers.go
// deleteTenant): everything that is not a user-owned table. It lives here,
// next to UserOwnedTables, so TestTenantWipeTables_SchemaGuard can check every
// predicate column against the migration DDL.
//
// (#HIGH-1 retest 2026-12-01) the hand-written copy in the handler claimed
// user_external_identities has a tenant_id column; it has none
// (001_all_up.sql:318), so every live DELETE /tenants/{id} failed with 42703
// after the user cascade was already fixed. Same bug class, second copy.
//
// ORDER MATTERS: entries that resolve through users / roles
// (user_external_identities, role_permissions) must run before the users and
// roles rows they select from are deleted; `users` is deliberately after both.
var TenantWipeTables = []WipeTable{
	{Name: "oauth_clients", SQL: "DELETE FROM oauth_clients WHERE tenant_id = $1::uuid"},
	{Name: "role_permissions", SQL: "DELETE FROM role_permissions WHERE role_id IN (SELECT id FROM roles WHERE tenant_id = $1::uuid)"}, // no tenant_id (001:149)
	{Name: "audit_events", SQL: "DELETE FROM audit_events WHERE tenant_id = $1::uuid"},
	{Name: "roles", SQL: "DELETE FROM roles WHERE tenant_id = $1::uuid"},
	{Name: "user_external_identities", SQL: "DELETE FROM user_external_identities WHERE user_id IN (SELECT id FROM users WHERE tenant_id = $1::uuid)"}, // no tenant_id (001:318)
	{Name: "users", SQL: "DELETE FROM users WHERE tenant_id = $1::uuid"},
	{Name: "conditional_access_store", SQL: "DELETE FROM conditional_access_store WHERE tenant_id = $1::uuid"},
	{Name: "tenant_branding", SQL: "DELETE FROM tenant_branding WHERE tenant_id = $1::uuid"},
}

// ownedTableByName is a test/diagnostic helper.
func ownedTableByName(name string) (OwnedTable, bool) {
	for _, t := range UserOwnedTables {
		if strings.EqualFold(t.Name, name) {
			return t, true
		}
	}
	return OwnedTable{}, false
}
