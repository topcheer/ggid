package service

// Service-level tests of the auth_ticket grant (R279): the grant a device
// session uses to turn the one-time ticket POST /api/v1/auth/anonymous mints
// into a token set, and the is_anonymous claim every token of such a user
// carries - on the ticket grant itself, on the refresh grant, and on
// /userinfo.

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	goredis "github.com/redis/go-redis/v9"
)

// ticketPool answers the users queries of the ticket and refresh grants:
// the active-status check, and the profile-claims query with is_anonymous.
// Role/permission lookups (Query) get an honest empty result set (#335).
type ticketPool struct {
	status      string
	anonymous   bool
	displayName string
}

func (p *ticketPool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "SELECT status FROM users"):
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 1 {
				if sp, ok := dest[0].(*string); ok {
					*sp = p.status
					return nil
				}
			}
			return stderrors.New("bad dest")
		}}
	case strings.Contains(sql, "FROM sessions"):
		// The revocation tier (#216 R86) fails closed on a pool error: a
		// token of this pool is not revoked, so say so with a row.
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 1 {
				if rp, ok := dest[0].(*bool); ok {
					*rp = false
					return nil
				}
			}
			return stderrors.New("bad dest")
		}}
	case strings.Contains(sql, "is_anonymous"):
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 3 {
				if ep, ok := dest[0].(*string); ok {
					*ep = "" // email: an anonymous user has none
				}
				if np, ok := dest[1].(*string); ok {
					*np = p.displayName
				}
				if ap, ok := dest[2].(*bool); ok {
					*ap = p.anonymous
				}
				return nil
			}
			return stderrors.New("bad dest")
		}}
	case strings.Contains(sql, "FROM users"):
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 2 {
				if ep, ok := dest[0].(*string); ok {
					*ep = ""
				}
				if np, ok := dest[1].(*string); ok {
					*np = p.displayName
				}
				return nil
			}
			return stderrors.New("bad dest")
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return stderrors.New("no rows") }}
}

func (p *ticketPool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &emptyRows{}, nil
}

func (p *ticketPool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

// newTicketGrantService is the harness the ticket tests share: miniredis
// for the tickets, a users pool with an anonymous active user, and a public
// client registered for refresh tokens.
func newTicketGrantService(t *testing.T, anonymous bool) (*OAuthService, *domain.OAuthClient) {
	t.Helper()
	svc, clientRepo, _, _ := newTestOAuthService()
	mr := miniredis.RunT(t)
	svc.SetRedisClient(&testRedisAdapter{c: goredis.NewClient(&goredis.Options{Addr: mr.Addr()})})
	svc.SetPool(&ticketPool{status: "active", anonymous: anonymous, displayName: "anon_0123456789abcdef"})

	client := &domain.OAuthClient{
		ID:         uuid.New(),
		ClientID:   "device-app",
		TenantID:   testTenantID,
		Type:       domain.ClientTypePublic,
		Enabled:    true,
		GrantTypes: []string{"refresh_token"},
		Scopes:     []string{"openid", "profile", "offline_access"},
	}
	if err := clientRepo.CreateClient(t.Context(), client); err != nil {
		t.Fatalf("seed client: %v", err)
	}
	return svc, client
}

func ticketClaims(t *testing.T, token string) jwt.MapClaims {
	t.Helper()
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		t.Fatalf("parse token: %v", err)
	}
	return claims
}

func TestAuthTicketGrant_HappyPath(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	userID := uuid.New()

	ticket, err := svc.IssueAuthTicket(t.Context(), testTenantID, userID, []string{"openid", "profile", "offline_access"}, 60*time.Second)
	if err != nil {
		t.Fatalf("IssueAuthTicket: %v", err)
	}

	resp, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{
		TenantID:   testTenantID,
		ClientID:   client.ClientID,
		AuthTicket: ticket,
	})
	if err != nil {
		t.Fatalf("AuthTicketGrant: %v", err)
	}
	if resp.AccessToken == "" {
		t.Error("expected non-empty access_token")
	}
	if resp.TokenType != "Bearer" {
		t.Errorf("expected Bearer, got %s", resp.TokenType)
	}
	if resp.ExpiresIn <= 0 {
		t.Errorf("expected positive expires_in, got %d", resp.ExpiresIn)
	}
	if resp.IDToken == "" {
		t.Error("expected id_token for openid scope")
	}
	if resp.RefreshToken == "" {
		t.Error("expected refresh_token for offline_access + refresh_token client")
	}
	if resp.Scope != "openid profile offline_access" {
		t.Errorf("unexpected scope %q", resp.Scope)
	}

	// is_anonymous is a claim of both tokens.
	access := ticketClaims(t, resp.AccessToken)
	if access["sub"] != userID.String() {
		t.Errorf("access token sub = %v, want %s", access["sub"], userID)
	}
	if access["is_anonymous"] != true {
		t.Errorf("access token is_anonymous = %v, want true", access["is_anonymous"])
	}
	idToken := ticketClaims(t, resp.IDToken)
	if idToken["is_anonymous"] != true {
		t.Errorf("id token is_anonymous = %v, want true", idToken["is_anonymous"])
	}

	// /userinfo reads the access token and shows the mark.
	info, err := svc.GetUserInfo(resp.AccessToken)
	if err != nil {
		t.Fatalf("GetUserInfo: %v", err)
	}
	if info.Sub != userID.String() {
		t.Errorf("userinfo sub = %q, want %s", info.Sub, userID)
	}
	if !info.IsAnonymous {
		t.Error("userinfo is_anonymous = false, want true")
	}
}

func TestAuthTicketGrant_SignedInUserIsNotAnonymous(t *testing.T) {
	svc, client := newTicketGrantService(t, false)
	userID := uuid.New()
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, userID, nil, 60*time.Second)

	resp, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: client.ClientID, AuthTicket: ticket})
	if err != nil {
		t.Fatalf("AuthTicketGrant: %v", err)
	}
	// A ticket without scopes falls back to the client's registered scopes.
	if resp.Scope != "openid profile offline_access" {
		t.Errorf("unexpected scope %q", resp.Scope)
	}
	if c := ticketClaims(t, resp.AccessToken); c["is_anonymous"] != false {
		t.Errorf("access token is_anonymous = %v, want false", c["is_anonymous"])
	}
	if c := ticketClaims(t, resp.IDToken); c["is_anonymous"] != false {
		t.Errorf("id token is_anonymous = %v, want false", c["is_anonymous"])
	}
	info, err := svc.GetUserInfo(resp.AccessToken)
	if err != nil {
		t.Fatalf("GetUserInfo: %v", err)
	}
	if info.IsAnonymous {
		t.Error("userinfo is_anonymous = true, want false")
	}
}

func TestAuthTicketGrant_ConsumedTicketCannotBeReplayed(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), nil, 60*time.Second)
	req := &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: client.ClientID, AuthTicket: ticket}

	if _, err := svc.AuthTicketGrant(t.Context(), req); err != nil {
		t.Fatalf("first redemption: %v", err)
	}
	_, err := svc.AuthTicketGrant(t.Context(), req)
	if err == nil {
		t.Fatal("expected the second redemption to fail")
	}
	gerr, ok := errors.AsGGIDError(err)
	if !ok || gerr.Code != errors.ErrUnauthenticated {
		t.Fatalf("expected unauthenticated, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "invalid auth ticket") {
		t.Errorf("unexpected message: %v", err)
	}
}

func TestAuthTicketGrant_TicketOfAnotherTenantRefused(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	otherTenant := uuid.MustParse("00000000-0000-0000-0000-000000000021")
	// The ticket was written for testTenantID; the client belongs to another tenant.
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), nil, 60*time.Second)

	_, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: otherTenant, ClientID: client.ClientID, AuthTicket: ticket})
	if err == nil {
		t.Fatal("expected tenant mismatch to fail")
	}
	if !strings.Contains(err.Error(), "tenant mismatch") && !strings.Contains(err.Error(), "client authentication failed") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAuthTicketGrant_NonPublicClientRefused_TicketUntouched(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	mr := miniredis.RunT(t)
	svc.SetRedisClient(&testRedisAdapter{c: goredis.NewClient(&goredis.Options{Addr: mr.Addr()})})
	svc.SetPool(&ticketPool{status: "active", anonymous: true})

	confidential := &domain.OAuthClient{
		ID:         uuid.New(),
		ClientID:   "web-app",
		TenantID:   testTenantID,
		Type:       domain.ClientTypeConfidential,
		Enabled:    true,
		GrantTypes: []string{"authorization_code", "refresh_token"},
		Scopes:     []string{"openid", "profile", "offline_access"},
	}
	if err := clientRepo.CreateClient(t.Context(), confidential); err != nil {
		t.Fatalf("seed client: %v", err)
	}
	public := &domain.OAuthClient{
		ID:         uuid.New(),
		ClientID:   "device-app",
		TenantID:   testTenantID,
		Type:       domain.ClientTypePublic,
		Enabled:    true,
		GrantTypes: []string{"refresh_token"},
		Scopes:     []string{"openid", "profile", "offline_access"},
	}
	if err := clientRepo.CreateClient(t.Context(), public); err != nil {
		t.Fatalf("seed client: %v", err)
	}

	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), nil, 60*time.Second)
	_, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: confidential.ClientID, AuthTicket: ticket})
	if err == nil {
		t.Fatal("expected a confidential client to be refused")
	}
	gerr, ok := errors.AsGGIDError(err)
	if !ok || gerr.Code != errors.ErrUnauthenticated {
		t.Fatalf("expected unauthenticated, got %T: %v", err, err)
	}

	// The refusal came before the ticket was consumed: the public client of
	// the tenant can still redeem it.
	if _, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: public.ClientID, AuthTicket: ticket}); err != nil {
		t.Fatalf("public client redemption after a confidential refusal: %v", err)
	}
}

func TestAuthTicketGrant_UnknownClientRefused(t *testing.T) {
	svc, _ := newTicketGrantService(t, true)
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), nil, 60*time.Second)
	_, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: "no-such-client", AuthTicket: ticket})
	if err == nil {
		t.Fatal("expected unknown client to be refused")
	}
	if !strings.Contains(err.Error(), "client authentication failed") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAuthTicketGrant_InactiveUserRefused(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	svc.SetPool(&ticketPool{status: "suspended", anonymous: true})
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), nil, 60*time.Second)
	_, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: client.ClientID, AuthTicket: ticket})
	if err == nil {
		t.Fatal("expected a suspended user to be refused")
	}
	if !strings.Contains(err.Error(), "not active") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAuthTicketGrant_NoRefreshTokenWithoutOfflineAccess(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, uuid.New(), []string{"openid"}, 60*time.Second)
	resp, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: client.ClientID, AuthTicket: ticket})
	if err != nil {
		t.Fatalf("AuthTicketGrant: %v", err)
	}
	if resp.RefreshToken != "" {
		t.Error("expected no refresh_token without offline_access")
	}
	if resp.Scope != "openid" {
		t.Errorf("unexpected scope %q", resp.Scope)
	}
}

func TestAuthTicketGrant_RefreshKeepsIsAnonymous(t *testing.T) {
	svc, client := newTicketGrantService(t, true)
	userID := uuid.New()
	ticket, _ := svc.IssueAuthTicket(t.Context(), testTenantID, userID, []string{"openid", "profile", "offline_access"}, 60*time.Second)
	first, err := svc.AuthTicketGrant(t.Context(), &AuthTicketGrantRequest{TenantID: testTenantID, ClientID: client.ClientID, AuthTicket: ticket})
	if err != nil {
		t.Fatalf("AuthTicketGrant: %v", err)
	}
	if first.RefreshToken == "" {
		t.Fatal("expected a refresh_token")
	}

	// The refresh_token grant, with the public client and no secret.
	refreshed, err := svc.RefreshToken(t.Context(), &RefreshTokenRequest{
		TenantID:     testTenantID,
		RefreshToken: first.RefreshToken,
		ClientID:     client.ClientID,
	})
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if refreshed.AccessToken == "" || refreshed.RefreshToken == "" {
		t.Fatal("expected rotated access_token and refresh_token")
	}
	if refreshed.IDToken == "" {
		t.Error("expected a fresh id_token for openid scope")
	}
	access := ticketClaims(t, refreshed.AccessToken)
	if access["sub"] != userID.String() {
		t.Errorf("refreshed access token sub = %v, want %s", access["sub"], userID)
	}
	if access["is_anonymous"] != true {
		t.Errorf("refreshed access token is_anonymous = %v, want true", access["is_anonymous"])
	}
	if c := ticketClaims(t, refreshed.IDToken); c["is_anonymous"] != true {
		t.Errorf("refreshed id token is_anonymous = %v, want true", c["is_anonymous"])
	}
	info, err := svc.GetUserInfo(refreshed.AccessToken)
	if err != nil {
		t.Fatalf("GetUserInfo: %v", err)
	}
	if !info.IsAnonymous {
		t.Error("userinfo is_anonymous = false after refresh, want true")
	}
}
