package domain

// (#961 R60) The DB column user_roles.scope_type is a PG ENUM
// ('global','organization','department','team','resource') - see
// deploy/migrations/001_all_up.sql:108. The HTTP layer used to hardcode
// "tenant", so every assign request 500'd with 22P01. Valid() is the
// in-code mirror of that vocabulary.

import "testing"

func TestScopeType_ValidMirrorsDBEnum(t *testing.T) {
	legal := []ScopeType{ScopeGlobal, ScopeOrganization, ScopeDepartment, ScopeTeam, ScopeResource}
	for _, s := range legal {
		if !s.Valid() {
			t.Errorf("scope_type %q must be valid (DB ENUM member)", s)
		}
	}
	// "tenant" is NOT in the ENUM - the exact literal that broke assigns.
	illegal := []ScopeType{"tenant", "", "Tenant", "org", "resource-scope", "global,organization"}
	for _, s := range illegal {
		if s.Valid() {
			t.Errorf("scope_type %q must be invalid (not a DB ENUM member)", s)
		}
	}
}
