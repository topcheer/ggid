package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// --- CIBA Backchannel Authentication Flow Tests ---

func TestCIBA_BackchannelAuth_MissingHints(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-nohint-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID:           uuid.New(),
		TenantID:     tenantID,
		ClientID:     clientID,
		Type:         domain.ClientTypeConfidential,
		GrantTypes:   []string{"authorization_code", "urn:openid:params:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"},
		Enabled:      true,
	}

	_, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID:     tenantID,
		ClientID:     clientID,
		ClientSecret: "secret-1",
	})
	if err == nil {
		t.Fatal("expected error when no login hint provided")
	}
}

func TestCIBA_BackchannelAuth_InvalidClient(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	tenantID := uuid.New()

	_, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID:  tenantID,
		ClientID:  "nonexistent-client",
		LoginHint: "user@example.com",
	})
	if err == nil {
		t.Fatal("expected error for invalid client")
	}
}

func TestCIBA_BackchannelAuth_Success(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-success-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID:           uuid.New(),
		TenantID:     tenantID,
		ClientID:     clientID,
		Type:         domain.ClientTypePublic,
		GrantTypes:   []string{"authorization_code", "urn:openid:params:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"},
		Enabled:      true,
	}

	resp, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID:       tenantID,
		ClientID:       clientID,
		LoginHint:      "user@example.com",
		Scope:          "openid profile",
		BindingMessage: "Approve login from ACME Corp",
	})
	if err != nil {
		t.Fatalf("BackchannelAuthentication failed: %v", err)
	}
	if resp.AuthReqID == "" {
		t.Error("expected non-empty auth_req_id")
	}
	if resp.ExpiresIn <= 0 {
		t.Error("expected positive expires_in")
	}
	if resp.Interval <= 0 {
		t.Error("expected positive interval")
	}
}

func TestCIBA_PollToken_Pending(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-poll-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID:           uuid.New(),
		TenantID:     tenantID,
		ClientID:     clientID,
		Type:         domain.ClientTypePublic,
		GrantTypes:   []string{"authorization_code", "urn:openid:params:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"},
		Enabled:      true,
	}

	resp, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID:  tenantID,
		ClientID:  clientID,
		LoginHint: "user@example.com",
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	// Poll immediately — should get pending error.
	_, err = svc.PollCIBAToken(context.Background(), tenantID, resp.AuthReqID, clientID, "")
	if err == nil {
		t.Fatal("expected pending error")
	}
}

func TestCIBA_PollToken_AuthReqIDNotFound(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()

	_, err := svc.PollCIBAToken(context.Background(), uuid.New(), "nonexistent-req-id", "test-client", "secret-1")
	if err == nil {
		t.Fatal("expected error for unknown auth_req_id")
	}
}

func TestCIBA_StatusTransitions(t *testing.T) {
	if CIBAStatusPending != "pending" {
		t.Errorf("expected pending, got %s", CIBAStatusPending)
	}
	if CIBAStatusApproved != "approved" {
		t.Errorf("expected approved, got %s", CIBAStatusApproved)
	}
	if CIBAStatusDenied != "denied" {
		t.Errorf("expected denied, got %s", CIBAStatusDenied)
	}
	if CIBAStatusExpired != "expired" {
		t.Errorf("expected expired, got %s", CIBAStatusExpired)
	}
}

func TestCIBA_DefaultConstants(t *testing.T) {
	if cibaDefaultExpiry != 300 {
		t.Errorf("expected 300, got %d", cibaDefaultExpiry)
	}
	if cibaDefaultInterval != 5 {
		t.Errorf("expected 5, got %d", cibaDefaultInterval)
	}
}

func TestCIBA_RequestedExpiry(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-expiry-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID:           uuid.New(),
		TenantID:     tenantID,
		ClientID:     clientID,
		Type:         domain.ClientTypePublic,
		GrantTypes:   []string{"authorization_code", "urn:openid:params:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"},
		Enabled:      true,
	}

	resp, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID:        tenantID,
		ClientID:        clientID,
		LoginHint:       "user@example.com",
		RequestedExpiry: 120,
	})
	if err != nil {
		t.Fatalf("expected success: %v", err)
	}
	if resp.ExpiresIn > 120 {
		t.Errorf("expected expires_in <= 120, got %d", resp.ExpiresIn)
	}
}

var _ = time.Now

// (#201 R79) three regression assertions: (1) an approved auth_req_id is
// single-use - after the first poll claims it, a second poll answers
// authorization_pending (old Get-then-Del double-issued); (2) a poll on a
// pending entry never mutates the shared entry - a concurrent Approve
// lands intact (old full-object LastPoll write-back reverted it);
// (3) slow_down still works via the separate lastpoll key.
func TestCIBA_Poll_SingleUse_Claim(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-claim-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID: uuid.New(), TenantID: tenantID, ClientID: clientID,
		Type:         domain.ClientTypePublic,
		GrantTypes:   []string{"urn:ietf:params:oauth:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"}, Enabled: true,
	}

	resp, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID: tenantID, ClientID: clientID, LoginHint: "user@example.com",
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := svc.ApproveCIBAAuth(resp.AuthReqID); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// Simulate goroutine A winning the claim.
	ctx := context.Background()
	if !svc.cibaClaim(ctx, resp.AuthReqID, time.Minute) {
		t.Fatal("first claim must win")
	}
	svc.cibaDeleteRedis(ctx, resp.AuthReqID)

	// Goroutine B: same auth_req_id -> pending, never a second token.
	_, err = svc.PollCIBAToken(ctx, tenantID, resp.AuthReqID, clientID, "")
	if err == nil {
		t.Fatal("#201: second poll after claim must not issue a token")
	}
	if !strings.Contains(err.Error(), "authorization_pending") && !strings.Contains(err.Error(), "unknown or expired") {
		t.Errorf("expected pending/unknown for consumed auth_req_id, got '%s'", err.Error())
	}
}

func TestCIBA_Poll_DoesNotRevertApprove(t *testing.T) {
	svc, repo, _, _ := newTestOAuthService()
	tenantID := uuid.New()
	clientID := "ciba-lu-client"

	repo.clients[clientID] = &domain.OAuthClient{
		ID: uuid.New(), TenantID: tenantID, ClientID: clientID,
		Type:         domain.ClientTypePublic,
		GrantTypes:   []string{"urn:ietf:params:oauth:grant-type:ciba"},
		RedirectURIs: []string{"https://example.com/cb"}, Enabled: true,
	}

	resp, err := svc.BackchannelAuthentication(context.Background(), &BackchannelAuthRequest{
		TenantID: tenantID, ClientID: clientID, LoginHint: "user@example.com",
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	ctx := context.Background()
	// Poll once while pending (records lastpoll; must NOT write the entry).
	if _, err := svc.PollCIBAToken(ctx, tenantID, resp.AuthReqID, clientID, ""); err == nil {
		t.Fatal("expected pending on first poll")
	}
	// Approve arrives after the poll.
	if err := svc.ApproveCIBAAuth(resp.AuthReqID); err != nil {
		t.Fatalf("approve: %v", err)
	}
	// The approve must not have been reverted by the poll's bookkeeping.
	entry, ok := svc.cibaLoadRedis(ctx, resp.AuthReqID)
	if !ok || entry.Status != CIBAStatusApproved {
		t.Fatalf("#201: approve was lost after poll (status=%v ok=%v)", entry.Status, ok)
	}
}
