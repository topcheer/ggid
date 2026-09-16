package repository

// UserOwnedTables (#379 R187 sa-128/sa-130) is the SINGLE ordered list of
// user-owned tables that lack ON DELETE CASCADE FKs to users and therefore
// need explicit cleanup when a user is hard-deleted. Previously THREE
// hand-synced copies drifted: repo DeleteUser (15 tables) vs the GDPR
// self-delete (16, +passkey_credentials) vs the tenant wipe (missing
// scim_group_members/oidc_refresh_tokens/oidc_id_tokens) - the drift
// orphaned live token rows on tenant delete.
//
// DeleteUser and the GDPR handler iterate this list with
// `DELETE FROM <t> WHERE user_id = $1 AND tenant_id = $2`; the tenant wipe
// derives its user-owned prefix with `DELETE FROM <t> WHERE tenant_id = $1`
// and then appends its tenant-only tables.
//
// NOTE: user_external_identities is deliberately absent - it carries a real
// ON DELETE CASCADE FK (001_all_up.sql:319) and self-cleans. passkey_credentials
// has zero INSERT sites today (dead table, see #381) but is kept in the list
// so the drift cannot resurrect if it goes live.
// api_keys is deliberately absent (#784 R31): it is a TENANT-level service
// key - 047_api_keys.sql has no user_id column and the auth create handler
// has no user-ownership concept - so `DELETE ... WHERE user_id=` on it 42703s
// and aborted every lock/disable/delete/GDPR tx. Do not re-add without first
// adding a real user_id column in a migration.
var UserOwnedTables = []string{
	"credentials",
	"passkey_credentials",
	"user_roles",
	"mfa_devices",
	"webauthn_credentials",
	"backup_codes",
	"sessions",
	"refresh_tokens",
	"oauth_authorization_codes",
	"password_history",
	"email_verification_tokens",
	"user_emails",
	"scim_group_members",
	"oidc_refresh_tokens",
	"oidc_id_tokens",
}
