package consent

import (
	"context"
	"strings"
	"testing"
)

func TestWithdrawCascade_NilPool(t *testing.T) {
	engine := NewEngine(nil)
	result, err := engine.WithdrawCascade(context.Background(), "user-1", "t1", "profile.read")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TriggerType != "consent_withdrawal" {
		t.Fatalf("expected trigger consent_withdrawal, got %s", result.TriggerType)
	}
	if result.AffectedTokens == 0 {
		t.Fatal("expected some affected tokens")
	}
	if result.AffectedSessions == 0 {
		t.Fatal("expected some affected sessions")
	}
	// Should have audit_log action.
	found := false
	for _, a := range result.Actions {
		if a.Type == "audit_log" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected audit_log action in cascade")
	}
}

func TestGDPRErase_NilPool(t *testing.T) {
	engine := NewEngine(nil)
	result, err := engine.GDPRErase(context.Background(), "user-1", "t1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TriggerType != "gdpr_erase" {
		t.Fatalf("expected trigger gdpr_erase, got %s", result.TriggerType)
	}
	// Should have delete_pii actions for 3 tables.
	piiCount := 0
	for _, a := range result.Actions {
		if a.Type == "delete_pii" {
			piiCount++
		}
	}
	if piiCount != 3 {
		t.Fatalf("expected 3 delete_pii actions, got %d", piiCount)
	}
	// Should have revoke_all_tokens.
	foundTokens := false
	for _, a := range result.Actions {
		if a.Type == "revoke_all_tokens" {
			foundTokens = true
		}
	}
	if !foundTokens {
		t.Fatal("expected revoke_all_tokens action")
	}
}

func TestGetCascadeLog_NilPool(t *testing.T) {
	engine := NewEngine(nil)
	results, err := engine.GetCascadeLog(context.Background(), "user-1", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results != nil {
		t.Fatal("nil pool should return nil results")
	}
}

func TestEnsureSchema_NilPool(t *testing.T) {
	engine := NewEngine(nil)
	err := engine.EnsureSchema(context.Background())
	if err != nil {
		t.Fatalf("nil pool EnsureSchema should not error: %v", err)
	}
}

func TestWithdrawCascade_ScopePropagation(t *testing.T) {
	engine := NewEngine(nil)
	result, _ := engine.WithdrawCascade(context.Background(), "user-1", "t1", "admin.write")
	if result.Scope != "admin.write" {
		t.Fatalf("expected scope admin.write, got %s", result.Scope)
	}
}

// (#252 R101) regression: the cascade must not fabricate success - SCIM
// notification is unwired, so no "ok" notify_app action may appear, and
// helper signatures must propagate errors (compile-time enforced by the
// ([]string, error) returns; the aggregation itself runs on every call).
func TestWithdrawCascade_NilPool_HonestSCIM(t *testing.T) {
	engine := NewEngine(nil)
	result, err := engine.WithdrawCascade(context.Background(), "user-1", "t1", "profile.read")
	if err != nil {
		t.Fatalf("nil-pool cascade must stay error-free (mock mode), got %v", err)
	}
	if result.NotifiedApps != 0 {
		t.Fatalf("#252 no SCIM notifier is wired - NotifiedApps must be 0, got %d", result.NotifiedApps)
	}
	for _, a := range result.Actions {
		if a.Type == "notify_app" && a.Status == "ok" {
			t.Fatal("#252 notify_app must never report ok - no notifier is wired")
		}
	}
	skipped := false
	for _, a := range result.Actions {
		if a.Type == "notify_app" && a.Status == "skipped" {
			skipped = true
		}
	}
	if !skipped {
		t.Fatal("#252 expected an honest skipped notify_app action")
	}
}

// (#252 R101) GDPRErase nil-pool path must stay mock-successful but never
// fabricate SCIM deactivation.
func TestGDPRErase_NilPool_NoFabricatedSCIM(t *testing.T) {
	engine := NewEngine(nil)
	result, err := engine.GDPRErase(context.Background(), "user-1", "t1")
	if err != nil {
		t.Fatalf("nil-pool GDPR erase must stay error-free (mock mode), got %v", err)
	}
	for _, a := range result.Actions {
		if a.Type == "notify_app" && a.Status == "ok" {
			t.Fatal("#252 GDPR erase must not report SCIM apps as notified")
		}
	}
}

// (#29 R44) Tenant RLS discipline: the cascade UPDATE...RETURNING helper
// must reject an invalid tenant id honestly instead of running unscoped.
// (The RLS tx path itself needs a live PostgreSQL - see docker PG replay
// notes in .ggcode/memory/r44 - so the unit nail pins the parse gate.)
func TestUpdateReturningIDs_InvalidTenantFailsClosed(t *testing.T) {
	engine := NewEngine(nil) // parse gate fires before any pool deref
	_, err := engine.updateReturningIDs(context.Background(), "not-a-uuid",
		`UPDATE refresh_tokens SET revoked_at = now() WHERE tenant_id = $1 RETURNING id::text`, "not-a-uuid")
	if err == nil {
		t.Fatal("invalid tenant id must fail closed, got nil")
	}
	if !strings.Contains(err.Error(), "invalid tenant id") {
		t.Fatalf("expected invalid tenant id error, got: %v", err)
	}
}
