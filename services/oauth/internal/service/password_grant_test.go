package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	pkgcrypto "github.com/ggid/ggid/pkg/crypto"
	gerr "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// --- PasswordGrant pool fakes ---

type fakeRow struct {
	scanFn func(dest ...any) error
}

func (r fakeRow) Scan(dest ...any) error { return r.scanFn(dest...) }

// fakePool implements PoolQuerier for PasswordGrant tests.
// QueryRow calls are answered in invocation order via rowFns; Query always
// errors so fetchUserPermissions/Roles degrade to empty lists.
type fakePool struct {
	userID   uuid.UUID
	credHash string
	// emailVerified is what the users row says. The password grant reads it
	// only when the deployment requires a verified email.
	emailVerified bool
}

func (p *fakePool) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM users") && strings.Contains(sql, "username"):
		return fakeRow{scanFn: func(dest ...any) error {
			// Combined query: SELECT u.id, c.secret, u.email_verified
			if len(dest) >= 2 {
				if idp, ok := dest[0].(*uuid.UUID); ok {
					*idp = p.userID
				}
				if sp, ok := dest[1].(*string); ok {
					*sp = p.credHash
				}
				if len(dest) >= 3 {
					if ev, ok := dest[2].(*bool); ok {
						*ev = p.emailVerified
					}
				}
				return nil
			}
			// Fallback: single dest (old format)
			if len(dest) == 1 {
				if idp, ok := dest[0].(*uuid.UUID); ok {
					*idp = p.userID
					return nil
				}
			}
			return errors.New("bad dest")
		}}
	case strings.Contains(sql, "FROM credentials"):
		return fakeRow{scanFn: func(dest ...any) error {
			if len(dest) == 1 {
				if sp, ok := dest[0].(*string); ok {
					*sp = p.credHash
					return nil
				}
			}
			return errors.New("bad dest")
		}}
	}
	return fakeRow{scanFn: func(dest ...any) error { return errors.New("no rows") }}
}

func (p *fakePool) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	// (#335 R147) role/permission lookups go through Query; the honest
	// fake shape is an empty result set, not a hard error.
	return &emptyRows{}, nil
}

func (p *fakePool) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

// --- (#899 R33) backup-code / TOTP error-classification fakes ---

// errRows: pgx.Rows whose iteration ends with Err set (a dropped
// connection mid-iteration).
type errRows struct{ *emptyRows }

func (errRows) Err() error { return errors.New("connection reset mid-iteration") }

// backupCodePool arms the MFA branch (mfaCount=1) and controls the
// backup_codes rows + mfa secret scan behavior.
type backupCodePool struct {
	fakePool
	rowsErr   error // non-nil: backup_codes iteration ends with Err set
	secretErr error // non-nil: mfa secret Scan returns this error
}

func (p *backupCodePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "COUNT(*) FROM mfa_devices"):
		return fakeRow{scanFn: func(dest ...any) error {
			if ip, ok := dest[0].(*int); ok {
				*ip = 1
				return nil
			}
			return errors.New("bad dest")
		}}
	case strings.Contains(sql, "SELECT secret FROM mfa_devices"):
		if p.secretErr != nil {
			return fakeRow{scanFn: func(dest ...any) error { return p.secretErr }}
		}
	}
	return p.fakePool.QueryRow(ctx, sql, args...)
}

func (p *backupCodePool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "FROM backup_codes") {
		if p.rowsErr != nil {
			return errRows{&emptyRows{}}, nil
		}
		return &emptyRows{}, nil
	}
	return p.fakePool.Query(ctx, sql, args...)
}

// --- Tests ---

func TestPasswordGrant_OfflineAccessIssuesRefreshToken(t *testing.T) {
	svc, clientRepo, _, tokenRepo := newTestOAuthService()
	userID := uuid.New()
	hash, err := pkgcrypto.HashPassword("correct-pass-123")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	svc.SetPool(&fakePool{userID: userID, credHash: hash})

	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	resp, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID: testTenantID,
		Username: "admin",
		Password: "correct-pass-123",
		ClientID: "ggid-console",
		Scope:    []string{"openid", "profile", "email", "offline_access"},
	})
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}
	if resp.AccessToken == "" {
		t.Error("expected access token")
	}
	if resp.RefreshToken == "" {
		t.Fatal("offline_access password grant must issue a refresh token")
	}
	if len(tokenRepo.refreshTokens) != 1 {
		t.Fatalf("expected 1 stored refresh token, got %d", len(tokenRepo.refreshTokens))
	}
	rec := tokenRepo.refreshTokens[0]
	if rec.FamilyID != rec.ID.String() {
		t.Errorf("FamilyID = %q, want family root %q", rec.FamilyID, rec.ID.String())
	}
	if rec.ClientID != client.ID || rec.UserID != userID {
		t.Errorf("record binding wrong: client=%v user=%v", rec.ClientID, rec.UserID)
	}
}

// passwordGrantFixture is the smallest PasswordGrant setup: a client allowed
// the grant, and a pool holding one right password for an account whose
// email is or is not verified.
func passwordGrantFixture(t *testing.T, emailVerified bool) *OAuthService {
	t.Helper()
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, err := pkgcrypto.HashPassword("correct-pass-123")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	svc.SetPool(&fakePool{userID: uuid.New(), credHash: hash, emailVerified: emailVerified})
	_ = clientRepo.CreateClient(context.Background(), &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	})
	return svc
}

func fixturePasswordGrant(svc *OAuthService, password string) (*TokenResponse, error) {
	return svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID: testTenantID,
		Username: "admin",
		Password: password,
		ClientID: "ggid-console",
		Scope:    []string{"openid", "profile", "email", "offline_access"},
	})
}

// With the deployment requiring a verified email, a right password for an
// account whose link was never opened gets no token. The password grant is a
// password login, and the auth service refuses that same account.
func TestPasswordGrant_UnverifiedEmailRefusedWhenRequired(t *testing.T) {
	svc := passwordGrantFixture(t, false)
	svc.SetRequireEmailVerification(true)

	resp, err := fixturePasswordGrant(svc, "correct-pass-123")
	if !errors.Is(err, ErrEmailVerificationRequired) {
		t.Fatalf("err = %v, want ErrEmailVerificationRequired", err)
	}
	if resp != nil {
		t.Fatal("expected no token response")
	}
}

// Opening the link is what lets the same account through.
func TestPasswordGrant_VerifiedEmailPassesWhenRequired(t *testing.T) {
	svc := passwordGrantFixture(t, true)
	svc.SetRequireEmailVerification(true)

	resp, err := fixturePasswordGrant(svc, "correct-pass-123")
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}
	if resp.AccessToken == "" {
		t.Error("expected access token")
	}
}

// The switch off, which is the default, leaves the grant as it was.
func TestPasswordGrant_UnverifiedEmailPassesWhenNotRequired(t *testing.T) {
	svc := passwordGrantFixture(t, false)

	resp, err := fixturePasswordGrant(svc, "correct-pass-123")
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}
	if resp.AccessToken == "" {
		t.Error("expected access token")
	}
}

// A wrong password still answers "invalid credentials" and nothing about
// verification: the check sits after the password on purpose, so somebody
// who does not know it learns nothing about the account.
func TestPasswordGrant_WrongPasswordIsNotAVerificationAnswer(t *testing.T) {
	svc := passwordGrantFixture(t, false)
	svc.SetRequireEmailVerification(true)

	_, err := fixturePasswordGrant(svc, "wrong-pass-456")
	if err == nil || errors.Is(err, ErrEmailVerificationRequired) {
		t.Fatalf("err = %v, want invalid credentials", err)
	}
	if !strings.Contains(err.Error(), "invalid credentials") {
		t.Errorf("err = %q, want invalid credentials", err)
	}
}

func TestPasswordGrant_NoOfflineAccess_NoRefreshToken(t *testing.T) {
	svc, clientRepo, _, tokenRepo := newTestOAuthService()
	hash, _ := pkgcrypto.HashPassword("correct-pass-123")
	svc.SetPool(&fakePool{userID: uuid.New(), credHash: hash})

	// Create the client with password grant support (required by the fix for bug #3)
	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	resp, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID: testTenantID,
		Username: "admin",
		Password: "correct-pass-123",
		ClientID: "ggid-console",
		Scope:    []string{"openid", "profile"},
	})
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}
	if resp.RefreshToken != "" {
		t.Error("no refresh token without offline_access")
	}
	if len(tokenRepo.refreshTokens) != 0 {
		t.Error("nothing should be stored")
	}
}

func TestPasswordGrant_WrongPassword(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, _ := pkgcrypto.HashPassword("correct-pass-123")
	svc.SetPool(&fakePool{userID: uuid.New(), credHash: hash})

	// Create the client with password grant support
	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID: testTenantID,
		Username: "admin",
		Password: "wrong",
		ClientID: "ggid-console",
		Scope:    []string{"openid"},
	})
	if err == nil {
		t.Error("wrong password must fail")
	}
}

func TestPasswordGrant_NoCredential_FailsClosed(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	// credHash empty → credentials query "returns no row".
	svc.SetPool(&fakePool{userID: uuid.New(), credHash: ""})

	// Create the client with password grant support
	client := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	}
	_ = clientRepo.CreateClient(context.Background(), client)

	_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID: testTenantID,
		Username: "admin",
		Password: "anything",
		ClientID: "ggid-console",
		Scope:    []string{"openid"},
	})
	if err == nil {
		t.Fatal("missing credential must fail closed, not skip verification")
	}
}

// (#899 R33) infra failures must surface as Internal, never as a flat
// "invalid backup code" / "invalid mfa code".
func TestPasswordGrant_BackupCode_InfraErrNotFlattened(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, _ := pkgcrypto.HashPassword("correct-pass-123")
	svc.SetPool(&backupCodePool{fakePool: fakePool{userID: uuid.New(), credHash: hash},
		rowsErr: errors.New("conn reset")})
	_ = clientRepo.CreateClient(context.Background(), testClient(t, clientRepo))

	_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID:   testTenantID,
		Username:   "admin",
		Password:   "correct-pass-123",
		ClientID:   "ggid-console",
		Scope:      []string{"openid"},
		BackupCode: "12345678",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	ge, ok := gerr.AsGGIDError(err)
	if !ok || ge.Code != gerr.ErrInternal {
		t.Fatalf("infra failure must be Internal, got %v", err)
	}
}

// (#899 R33) a genuine no-match is still the business Unauthenticated arm.
func TestPasswordGrant_BackupCode_BusinessFail(t *testing.T) {
	svc, clientRepo, _, _ := newTestOAuthService()
	hash, _ := pkgcrypto.HashPassword("correct-pass-123")
	svc.SetPool(&backupCodePool{fakePool: fakePool{userID: uuid.New(), credHash: hash}})
	_ = clientRepo.CreateClient(context.Background(), testClient(t, clientRepo))

	_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
		TenantID:   testTenantID,
		Username:   "admin",
		Password:   "correct-pass-123",
		ClientID:   "ggid-console",
		Scope:      []string{"openid"},
		BackupCode: "00000000",
	})
	ge, ok := gerr.AsGGIDError(err)
	if !ok || ge.Code != gerr.ErrUnauthenticated {
		t.Fatalf("no-match must stay Unauthenticated, got %v", err)
	}
}

// (#899 R33) TOTP secret scan error is infra (Internal); ErrNoRows stays
// the business "invalid mfa code" path.
func TestPasswordGrant_TOTPSecret_ScanErrorClassified(t *testing.T) {
	for _, tc := range []struct {
		name      string
		secretErr error
		wantCode  gerr.ErrorCode
	}{
		{"scan error is Internal", errors.New("disk i/o error"), gerr.ErrInternal},
		{"ErrNoRows stays business", pgx.ErrNoRows, gerr.ErrUnauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, clientRepo, _, _ := newTestOAuthService()
			hash, _ := pkgcrypto.HashPassword("correct-pass-123")
			svc.SetPool(&backupCodePool{fakePool: fakePool{userID: uuid.New(), credHash: hash},
				secretErr: tc.secretErr})
			_ = clientRepo.CreateClient(context.Background(), testClient(t, clientRepo))

			_, err := svc.PasswordGrant(context.Background(), &PasswordGrantRequest{
				TenantID: testTenantID,
				Username: "admin",
				Password: "correct-pass-123",
				ClientID: "ggid-console",
				Scope:    []string{"openid"},
				MFACode:  "000000",
			})
			ge, ok := gerr.AsGGIDError(err)
			if !ok || ge.Code != tc.wantCode {
				t.Fatalf("got %v, want code %v", err, tc.wantCode)
			}
		})
	}
}

// testClient builds the standard password-grant client fixture.
func testClient(t *testing.T, repo *mockClientRepo) *domain.OAuthClient {
	t.Helper()
	return &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "ggid-console",
		Name:       "Console",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"password", "authorization_code", "refresh_token"},
		Enabled:    true,
	}
}
