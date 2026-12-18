// Package service implements the business logic for the Identity Service.
package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/pkg/crypto"
	gerr "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/rls"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// validateUsername enforces the #255 R103 charset gate at every write
// boundary. Extracted (#290 R118) so UpdateUser can share it: once #284
// made users.username writable, the SCIM PUT/PATCH surfaces had NO gate -
// 'victim@tenant.com' as a userName recreated the cross-account login
// ambiguity in the OR-resolution (username = $2 OR email = $2).
func validateUsername(name string) error {
	if strings.ContainsAny(name, "@ \t\n\r") || strings.HasPrefix(name, "+") || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return gerr.InvalidArgument("username must not contain '@', whitespace, control characters, or a leading '+'")
	}
	return nil
}

// IdentityService implements the core identity management operations.
type IdentityService struct {
	repo repository.UserRepository
	// (#270 R110) quota enforcement lives here, not in the REST handler:
	// SCIM single, SCIM bulk, and CSV import call CreateUser directly and
	// previously bypassed user_count entirely (3 of 4 create paths).
	quota QuotaClaimer
}

// QuotaClaimer is the quota surface the service needs (implemented by the
// server package's quota repo).
type QuotaClaimer interface {
	ClaimLimit(ctx context.Context, tenantID, metric string) (int, error)
	ClaimUsage(ctx context.Context, tenantID, metric string, limit int) (bool, error)
	IncrementUsage(ctx context.Context, tenantID, metric string, delta int) error
}

// SetQuotaClaimer wires the quota repo; nil disables enforcement (tests).
func (s *IdentityService) SetQuotaClaimer(q QuotaClaimer) { s.quota = q }

// NewIdentityService creates a new IdentityService.
func NewIdentityService(repo repository.UserRepository) *IdentityService {
	return &IdentityService{repo: repo}
}

// Pool returns the underlying connection pool for direct queries.
// Nil-receiver safe: handlers built without a service (tests, degraded
// startup) must get a nil pool - and answer 503 - rather than panic.
func (s *IdentityService) Pool() *pgxpool.Pool {
	if s == nil || s.repo == nil {
		return nil
	}
	return s.repo.Pool()
}

// --- User CRUD ---

// CreateUser creates a new user with a hashed password.
// GetUserByEmail is a tenant-scoped unique-index point lookup used by the
// JIT external-login hot path (#126 R52).
func (s *IdentityService) GetUserByEmail(ctx context.Context, tenantID uuid.UUID, email string) (*domain.User, error) {
	return s.repo.GetUserByEmail(ctx, tenantID, email)
}

func (s *IdentityService) CreateUser(ctx context.Context, input *domain.CreateUserInput) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}

	// Validate input lengths to prevent DoS and data corruption.
	// (#483(E) R275) Phone cap was 32 while the column is VARCHAR(20)
	// (mig 001:224): 21-32 char values passed every gate then died at
	// INSERT with a generic 500. The service gate is the single write
	// boundary for the six direct callers (JIT, SCIM single+bulk,
	// bulk_import, CSV, bootstrap) - align it to the column.
	if len(input.Username) > 255 || len(input.Email) > 320 || len(input.DisplayName) > 255 || len(input.Phone) > 20 || len(input.Locale) > 10 || len(input.Timezone) > 64 {
		return nil, gerr.InvalidArgument("input field exceeds maximum length")
	}

	// SECURITY (#346 R161): ASCII-only emails at the same single write
	// boundary. The HTTP-layer gates (auth register, createUser handler)
	// miss the six direct callers of this funnel (JIT provisioning, SCIM
	// single + bulk - which validates nothing at all, bulk_import, CSV
	// import, system bootstrap). mail.ParseAddress is RFC 6532 and accepts
	// non-ASCII that renders pixel-identical to ASCII (U+00AD soft hyphen,
	// Cyrillic homoglyphs); lower() below is byte-equivalence for non-ASCII,
	// so homoglyph twins of any existing email pass every uniqueness check.
	// IDN domains arrive punycode-encoded (xn--) on the wire, so rejecting
	// >0x7F is safe for legitimate traffic.
	for i := 0; i < len(input.Email); i++ {
		if input.Email[i] > 0x7F {
			return nil, gerr.InvalidArgument("email must contain only ASCII characters")
		}
	}

	// SECURITY (#250 R100): normalize the email at the single write boundary
	// every creation path funnels through (direct, JIT, SCIM, registration).
	// Emails were stored verbatim while the UNIQUE(tenant_id,email) is
	// case-sensitive - User@x.com and user@x.com became two accounts and the
	// exact-match lookups (password reset, JIT, social bind) split identity
	// across the twins.
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))

	// SECURITY (#255 R103): username charset. Self-registration always
	// validated ([a-zA-Z0-9_.-]); the admin/SCIM/JIT/bulk paths funnel
	// here with length-only checks, so a username like "bob@evil.com" (=
	// another user's email) or "+15551234567" (phone-routed) made
	// FindByIDentifier resolve indeterminately across accounts and
	// login_orchestrator misclassify the identifier permanently.
	if err := validateUsername(input.Username); err != nil {
		return nil, err
	}

	// SECURITY (R200 sa-176): lowercase the username at the same write
	// boundary as the email above - login_orchestrator lowercases the
	// identifier before the exact-match lookup, so a mixed-case "Alice"
	// created via admin/SCIM/JIT could never log in by username, and the
	// case-sensitive dup-check let Alice/alice coexist as twin accounts
	// (same shape as the #250 email twins; #258 fixed only the LDAP path).
	input.Username = strings.ToLower(strings.TrimSpace(input.Username))

	// Check for existing username or email.
	if existing, _ := s.repo.GetUserByUsername(ctx, tc.TenantID, input.Username); existing != nil {
		return nil, gerr.AlreadyExists("user", "")
	}
	if existing, _ := s.repo.GetUserByEmail(ctx, tc.TenantID, input.Email); existing != nil {
		return nil, gerr.AlreadyExists("email", "")
	}

	// Validate password.
	if input.Password == "" {
		return nil, gerr.InvalidArgument("password cannot be empty")
	}
	// SECURITY: Enforce password complexity on all user creation paths.
	// registration_handler.go validates self-registration, but CreateUser is
	// also called by bulk_import and admin-create paths that bypass it.
	// Without this, weak passwords like "1" could be set via API.
	if err := validatePasswordComplexity(input.Password); err != nil {
		return nil, err
	}

	// Hash the password.
	hash, err := crypto.HashPassword(input.Password)
	if err != nil {
		return nil, gerr.Internal("hash password", err)
	}

	if input.Locale == "" {
		input.Locale = "en"
	}

	// (#270 R110) claim a user_count unit for EVERY creation path (REST,
	// SCIM single/bulk, CSV import) before the row exists; fail-closed on
	// quota read errors, 429-mappable refusal, -1 compensation if any
	// later step fails (mirrors the old REST-handler ordering).
	if s.quota != nil {
		limit, qerr := s.quota.ClaimLimit(ctx, tc.TenantID.String(), "user_count")
		if qerr != nil {
			slog.Error("CreateUser: quota limit read failed (fail-closed)", "error", qerr, "tenant_id", tc.TenantID)
			return nil, gerr.New(gerr.ErrInternal, "quota service unavailable")
		}
		ok, qerr := s.quota.ClaimUsage(ctx, tc.TenantID.String(), "user_count", limit)
		if qerr != nil {
			slog.Error("CreateUser: quota claim failed (fail-closed)", "error", qerr, "tenant_id", tc.TenantID)
			return nil, gerr.New(gerr.ErrInternal, "quota service unavailable")
		}
		if !ok {
			return nil, gerr.New(gerr.ErrResourceExhausted, "user quota exceeded for this tenant")
		}
	}

	user := &domain.User{
		ID:            uuid.New(),
		TenantID:      tc.TenantID,
		Username:      input.Username,
		Email:         input.Email,
		Phone:         input.Phone,
		Status:        domain.UserStatusActive,
		EmailVerified: false,
		DisplayName:   input.DisplayName,
		Locale:        input.Locale,
		Timezone:      input.Timezone,
		PasswordHash:  hash,
	}

	// (#277 R112) rollback is both-stores: on any post-claim failure the
	// users row must be removed too, else a ghost ACTIVE user holds the
	// UNIQUE(tenant_id,username) slot (retries get AlreadyExists forever,
	// with a live credential row) while the quota unit was released -
	// AddUserEmail failure is a COMMON path (user_emails email is GLOBALLY
	// unique across tenants).
	userCommitted := false
	compensate := func() {
		if userCommitted {
			if pool := s.Pool(); pool != nil {
				// Rows this function may have written after the users row
				// (the users table has no FK cascade - DeleteUser does its
				// own 15-table sweep, mirror the touched subset here).
				//
				// All three tables are under row-level security, so the sweep
				// runs in one transaction that names the tenant: a bare pooled
				// statement sees none of the rows, removes nothing and reports
				// no error for it. user_emails has no tenant_id column - an
				// address belongs to its user.
				sweep := []struct {
					sql  string
					args []any
				}{
					{`DELETE FROM credentials WHERE user_id = $1 AND tenant_id = $2`, []any{user.ID, tc.TenantID}},
					{`DELETE FROM user_emails WHERE user_id = $1`, []any{user.ID}},
					{`DELETE FROM users WHERE id = $1 AND tenant_id = $2`, []any{user.ID, tc.TenantID}},
				}
				// (#289 R118) compensating writes must outlive the
				// request they compensate: the request ctx is often the
				// reason the primary path failed (client disconnect, bulk
				// 15s deadline) - reusing it guarantees the rollback
				// fails too (pgx rejects any Exec on a canceled ctx).
				cctx := context.WithoutCancel(ctx)
				tx, err := rls.BeginTxWithTenant(cctx, pool)
				if err != nil {
					slog.Error("CreateUser: ghost-user rollback could not start (quota released but row remains)",
						"user_id", user.ID, "tenant_id", tc.TenantID, "error", err)
				} else {
					// One statement per Exec: pgx's default extended protocol
					// REJECTS multi-statement Execs that carry bind args
					// ("cannot insert multiple commands into a prepared
					// statement") - a combined sweep would silently fail at
					// every production invocation (sa-171).
					//
					// All or nothing: removing the users row but leaving its
					// address behind would trade one ghost for another, since
					// user_emails.email is unique across tenants.
					failed := false
					for _, q := range sweep {
						if _, err := tx.Exec(cctx, q.sql, q.args...); err != nil {
							failed = true
							slog.Error("CreateUser: ghost-user rollback step failed (quota released but row remains)",
								"query", q.sql, "user_id", user.ID, "tenant_id", tc.TenantID, "error", err)
						}
					}
					if failed {
						_ = tx.Rollback(cctx)
					} else if err := tx.Commit(cctx); err != nil {
						slog.Error("CreateUser: ghost-user rollback commit failed (quota released but row remains)",
							"user_id", user.ID, "tenant_id", tc.TenantID, "error", err)
					}
				}
			}
		}
		if s.quota != nil {
			if relErr := s.quota.IncrementUsage(context.WithoutCancel(ctx), tc.TenantID.String(), "user_count", -1); relErr != nil {
				slog.Warn("quota claim release failed", "tenant_id", tc.TenantID, "error", relErr)
			}
		}
	}

	if err := s.repo.CreateUser(ctx, user); err != nil {
		compensate()
		return nil, err
	}
	userCommitted = true

	// Also create a credential record in the credentials table so the auth
	// service can authenticate this user (auth queries credentials, not users).
	// credentials is under row-level security (mig 047): like repo.CreateUser,
	// the statement has to run in a transaction that names the tenant, or the
	// application role is refused (42501) and every creation path - REST, SCIM,
	// import, self-registration - fails after the users row is already there.
	if pool := s.Pool(); pool != nil {
		if _, err := rls.WithTenantExec(ctx, pool, `
			INSERT INTO credentials (tenant_id, user_id, type, identifier, secret, enabled)
			VALUES ($1, $2, 'password', $3, $4, true)
			ON CONFLICT DO NOTHING
		`, tc.TenantID, user.ID, input.Username, hash); err != nil {
			slog.Error("CreateUser: failed to create credential record", "error", err, "user_id", user.ID)
			compensate()
			return nil, fmt.Errorf("failed to create credential: %w", err)
		}
	}

	// Create the primary email record.
	pEmail, err := s.repo.AddUserEmail(ctx, tc.TenantID, user.ID, input.Email)
	if err != nil {
		compensate()
		return nil, err
	}

	// Set as primary.
	_, err = s.repo.SetPrimaryEmail(ctx, tc.TenantID, user.ID, pEmail.ID)
	if err != nil {
		compensate()
		return nil, err
	}

	user.PrimaryEmailID = &pEmail.ID
	return user, nil
}

// GetUser retrieves a user by ID.
// GetUserByUsername wraps the repo lookup (used by the JIT fallback to
// detect username collisions before appending a hash suffix, #255 R103).
func (s *IdentityService) GetUserByUsername(ctx context.Context, tenantID uuid.UUID, username string) (*domain.User, error) {
	return s.repo.GetUserByUsername(ctx, tenantID, username)
}

func (s *IdentityService) GetUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.GetUserByID(ctx, tc.TenantID, id)
}

// ListUsers returns a paginated list of users.
func (s *IdentityService) ListUsers(ctx context.Context, filter *domain.ListUsersFilter) (*domain.ListUsersResult, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	filter.TenantID = tc.TenantID
	return s.repo.ListUsers(ctx, filter)
}

// UpdateUser updates mutable user fields.
func (s *IdentityService) UpdateUser(ctx context.Context, id uuid.UUID, input *domain.UpdateUserInput) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	// (#290 R118) mirror CreateUser's gates for the fields the update
	// now persists (#284): username charset + per-field lengths.
	if input.Username != nil {
		if len(*input.Username) > 255 {
			return nil, gerr.InvalidArgument("username exceeds maximum length")
		}
		if err := validateUsername(*input.Username); err != nil {
			return nil, err
		}
	}
	if input.Email != nil {
		// SECURITY (#375 R180): the update path used to pass Email through
		// with a length check only - the SCIM PUT/bulk PATCH producers ship
		// raw emails[0].Value, and users_tenant_email_uk is case-sensitive,
		// so User@x.com coexisted with user@x.com and the lower-equality
		// read lookups (password reset, JIT, social bind) resolved
		// arbitrarily between the twins - the exact #250 R100 case-twin
		// split, reopened via update. Normalize identically to CreateUser
		// and dedup against the tenant excluding the user being edited.
		e := strings.ToLower(strings.TrimSpace(*input.Email))
		if len(e) > 320 {
			return nil, gerr.InvalidArgument("email exceeds maximum length")
		}
		if existing, _ := s.repo.GetUserByEmail(ctx, tc.TenantID, e); existing != nil && existing.ID != id {
			return nil, gerr.AlreadyExists("email", "")
		}
		input.Email = &e
	}
	if input.DisplayName != nil && len(*input.DisplayName) > 255 {
		return nil, gerr.InvalidArgument("display name exceeds maximum length")
	}
	if input.Phone != nil && len(*input.Phone) > 20 {
		// (#483(E) R275) same VARCHAR(20) column (mig 001:224) as the
		// create funnel - update path previously kept the stale 32 cap.
		return nil, gerr.InvalidArgument("phone exceeds maximum length")
	}
	return s.repo.UpdateUser(ctx, tc.TenantID, id, input)
}

// DeleteUser soft-deletes a user.
func (s *IdentityService) DeleteUser(ctx context.Context, id uuid.UUID) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	if err := s.repo.DeleteUser(ctx, tc.TenantID, id); err != nil {
		return err
	}
	// (#261 follow-up, R113) release the user_count unit: the ONLY decrement
	// in the codebase was CreateUser's compensate() - every successful
	// delete permanently leaked a unit (create+delete cycles exhausted
	// max_users while live users went to zero; SCIM bulk DELETE accelerated
	// it). Safe now that RestoreUser re-claims symmetrically below - the
	// r110 W2 note (restore-without-reclaim undercount) is closed by that
	// pairing. Best-effort: a release failure logs loudly rather than
	// failing the already-committed delete.
	if s.quota != nil {
		if relErr := s.quota.IncrementUsage(context.WithoutCancel(ctx), tc.TenantID.String(), "user_count", -1); relErr != nil {
			slog.Warn("DeleteUser: quota unit release failed (usage now overcounts)", "tenant_id", tc.TenantID, "user_id", id, "error", relErr)
		}
	}
	return nil
}

// RestoreUser restores a soft-deleted user (status → active).
//
// (#276 R112) DeleteUser hard-deletes 15 child tables in its transaction;
// blindly flipping status back to active produced a half-orphaned ACTIVE
// user with no credentials/roles/emails that could never log in while
// every caller got a 200. Restore is therefore gated: the user must be in
// the deleted state, and the credential row must still exist (otherwise
// the admin must use the password-reset flow to re-provision before the
// account is usable - restoring without it would recreate the silent
// login-impossible state).
func (s *IdentityService) RestoreUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	// (#283 R115) GetUserByID filters deleted rows - it 404'd on exactly
	// the users restore exists for, making the whole flow dead in
	// production (the gate+claim below only ever ran in mock tests).
	current, err := s.repo.GetUserByIDAnyStatus(ctx, tc.TenantID, id)
	if err != nil {
		return nil, err
	}
	if current.Status != domain.UserStatusDeleted {
		return nil, gerr.InvalidArgument("user is not in the deleted state")
	}
	if pool := s.Pool(); pool != nil {
		var n int
		// sa-183: credentials is RLS-covered (mig 047) - a raw pool read
		// never sets app.tenant_id and reports 'no credentials' under
		// non-superuser roles; use the RLS-aware query helper.
		//
		// (#286 R116) the gate previously refused only on
		// qerr==nil && n==0 - a real query error (pool exhausted,
		// transient disconnect, ctx cancel) fell through to claim+flip
		// and revived a credential-less half-orphan during exactly the
		// degraded-DB conditions that fail the read. Fail closed.
		qerr := rls.WithTenantQueryRow(ctx, pool,
			`SELECT count(*) FROM credentials WHERE user_id = $1 AND tenant_id = $2`,
			id, tc.TenantID).Scan(&n)
		if qerr != nil {
			return nil, gerr.New(gerr.ErrInternal, "credential gate unavailable; refusing to restore")
		}
		if n == 0 {
			return nil, gerr.New(gerr.ErrFailedPrecondition,
				"user was cascade-deleted with no credentials remaining; reset the user's password first to re-provision")
		}
	}
	// (#261 follow-up, R113) re-claim the unit released at delete time -
	// DeleteUser decremented, so restoring without re-claiming would
	// undercount usage (the r110 W2 scenario). Claimed BEFORE the status
	// flip so a quota-full tenant gets a clean 429 refusal instead of an
	// un-counted active user.
	if s.quota != nil {
		limit, qerr := s.quota.ClaimLimit(ctx, tc.TenantID.String(), "user_count")
		if qerr != nil {
			return nil, gerr.New(gerr.ErrInternal, "quota service unavailable")
		}
		ok, qerr := s.quota.ClaimUsage(ctx, tc.TenantID.String(), "user_count", limit)
		if qerr != nil {
			return nil, gerr.New(gerr.ErrInternal, "quota service unavailable")
		}
		if !ok {
			return nil, gerr.New(gerr.ErrResourceExhausted, "user quota exceeded for this tenant; free quota before restoring")
		}
	}
	// (#283 R115) the flip itself is a conditional UPDATE owned by the
	// repo (status='deleted' predicate + RowsAffected) so a concurrent
	// double-restore or a racing admin activate cannot both win; on a
	// flip failure after a successful claim, release the unit back
	// (mirror of CreateUser's compensate, closes the R113 no-compensation
	// gap sa-181 flagged).
	user, err := s.repo.RestoreDeletedUser(ctx, tc.TenantID, id)
	if err != nil {
		if s.quota != nil {
			if relErr := s.quota.IncrementUsage(context.WithoutCancel(ctx), tc.TenantID.String(), "user_count", -1); relErr != nil {
				slog.Warn("RestoreUser: claim compensation failed (usage overcounts)", "tenant_id", tc.TenantID, "user_id", id, "error", relErr)
			}
		}
		return nil, err
	}
	return user, nil
}

// LockUser locks a user account.
func (s *IdentityService) LockUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.setStatus(ctx, id, domain.UserStatusLocked)
}

// UnlockUser reactivates a locked user.
func (s *IdentityService) UnlockUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.setStatus(ctx, id, domain.UserStatusActive)
}

// DisableUser disables a user account (admin action).
func (s *IdentityService) DisableUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.setStatus(ctx, id, domain.UserStatusDisabled)
}

// DeactivateUser deactivates a user account (sets status to inactive/disabled,
// prevents authentication). Alias for DisableUser with semantic clarity.
func (s *IdentityService) DeactivateUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.setStatus(ctx, id, domain.UserStatusDisabled)
}

// ActivateUser re-activates a deactivated user (sets status to active).
func (s *IdentityService) ActivateUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	return s.setStatus(ctx, id, domain.UserStatusActive)
}

func (s *IdentityService) setStatus(ctx context.Context, id uuid.UUID, status domain.UserStatus) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.SetUserStatus(ctx, tc.TenantID, id, status)
}

// SetUserStatus is the exported version for use by HTTP handlers.
func (s *IdentityService) SetUserStatus(ctx context.Context, id uuid.UUID, status domain.UserStatus) (*domain.User, error) {
	return s.setStatus(ctx, id, status)
}

// --- Registration & Email Verification ---

// RegisterUser creates a new self-registered user and returns a verification token.
// In production, the token is sent via email; in dev mode it is returned directly.
func (s *IdentityService) RegisterUser(ctx context.Context, input *domain.CreateUserInput) (*domain.User, string, error) {
	user, err := s.CreateUser(ctx, input)
	if err != nil {
		return nil, "", err
	}

	// Generate email verification token.
	plaintextToken, err := crypto.GenerateRandomToken(32)
	if err != nil {
		return nil, "", gerr.Internal("generate token", err)
	}

	tc, _ := tenant.FromContext(ctx)

	// Find the primary email to attach the token to.
	emails, err := s.repo.ListUserEmails(ctx, tc.TenantID, user.ID)
	if err != nil || len(emails) == 0 {
		return nil, "", gerr.Internal("list user emails", err)
	}

	tokenHash := hashTokenSHA256(plaintextToken)
	vToken := &domain.EmailVerificationToken{
		ID:        uuid.New(),
		TenantID:  tc.TenantID,
		UserID:    user.ID,
		EmailID:   emails[0].ID,
		TokenHash: tokenHash,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}

	if err := s.repo.CreateEmailVerificationToken(ctx, vToken); err != nil {
		return nil, "", err
	}

	return user, plaintextToken, nil
}

// VerifyEmail consumes a verification token and marks the email as verified.
func (s *IdentityService) VerifyEmail(ctx context.Context, token string) (*uuid.UUID, error) {
	tokenHash := hashTokenSHA256(token)
	vToken, err := s.repo.ConsumeEmailVerificationToken(ctx, tokenHash)
	if err != nil {
		return nil, err
	}

	// (#MEDIUM-2) consumption used to be a no-op beyond the token row: the
	// email never got verified_at and - with self-registration now creating
	// DISABLED credentials - the admin could never log in. Mark the email
	// verified and flip ONLY the credentials that self-registration gated
	// (tagged in credentials.metadata) back on. A credential an admin
	// disabled for any other reason must not be revived by this path.
	pool := s.Pool()
	if pool == nil {
		return &vToken.UserID, nil
	}
	// The three statements write users, user_emails and credentials, all under
	// row-level security: they reach the tenant's rows only when the
	// transaction names the tenant. The token row carries none, so the
	// tenant has to come from the caller's context (rls.WithTenantExec falls
	// back to the plain statement when there is none, as before).
	if _, err := rls.WithTenantExec(ctx, pool,
		`UPDATE user_emails SET verified_at = NOW() WHERE id = $1 AND verified_at IS NULL`,
		vToken.EmailID); err != nil {
		return nil, gerr.Internal("mark email verified", err)
	}
	// users.email_verified is what the login check reads when the deployment
	// requires verified emails. It stayed FALSE after this flow, so an
	// address verified here still could not sign in.
	if _, err := rls.WithTenantExec(ctx, pool,
		`UPDATE users SET email_verified = TRUE, updated_at = NOW() WHERE id = $1`,
		vToken.UserID); err != nil {
		return nil, gerr.Internal("mark user email verified", err)
	}
	if _, err := rls.WithTenantExec(ctx, pool,
		`UPDATE credentials SET enabled = TRUE, updated_at = NOW()
		 WHERE user_id = $1 AND type = 'password' AND enabled = FALSE
		   AND metadata->>'email_verification_gated' = 'true'`,
		vToken.UserID); err != nil {
		return nil, gerr.Internal("enable verified credentials", err)
	}
	return &vToken.UserID, nil
}

// MarkEmailVerified records a user's email as verified on the caller's word:
// no token is consumed here. The auth service calls it when a user opens a
// verification link it issued, and a tenant administrator may call it to
// confirm an address by hand. email, when given, is the address that was
// proven; it has to be one of the user's, because a link sent to an old
// address says nothing about a new one.
func (s *IdentityService) MarkEmailVerified(ctx context.Context, userID uuid.UUID, email string) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	pool := s.Pool()
	if pool == nil {
		return nil, gerr.Internal("mark email verified", fmt.Errorf("database not configured"))
	}
	email = strings.ToLower(strings.TrimSpace(email))
	// users and user_emails are under row-level security: their rows are
	// visible only inside a transaction that names the tenant. On a bare
	// pooled connection the ownership check below finds no address and the
	// update touches nothing, without any error.
	tx, err := rls.BeginTxWithTenant(ctx, pool)
	if err != nil {
		return nil, gerr.Internal("mark email verified", err)
	}
	defer tx.Rollback(ctx)
	if email != "" {
		var owned bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM user_emails WHERE user_id = $1 AND lower(email) = $2)`,
			userID, email).Scan(&owned); err != nil {
			return nil, gerr.Internal("check email ownership", err)
		}
		if !owned {
			return nil, gerr.InvalidArgument("email does not belong to the user")
		}
	}
	tag, err := tx.Exec(ctx,
		`UPDATE users SET email_verified = TRUE, updated_at = NOW() WHERE id = $1 AND tenant_id = $2`,
		userID, tc.TenantID)
	if err != nil {
		return nil, gerr.Internal("mark email verified", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, gerr.NotFound("user", userID.String())
	}
	if email != "" {
		if _, err := tx.Exec(ctx,
			`UPDATE user_emails SET verified_at = NOW()
			 WHERE user_id = $1 AND lower(email) = $2 AND verified_at IS NULL`,
			userID, email); err != nil {
			return nil, gerr.Internal("mark email address verified", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, gerr.Internal("mark email verified", err)
	}
	return s.GetUser(ctx, userID)
}

// --- Multi-Email Management ---

func (s *IdentityService) ListUserEmails(ctx context.Context, userID uuid.UUID) ([]*domain.UserEmail, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.ListUserEmails(ctx, tc.TenantID, userID)
}

func (s *IdentityService) AddUserEmail(ctx context.Context, userID uuid.UUID, email string) (*domain.UserEmail, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}

	// SECURITY (#256 R103): the same funnel as CreateUser - this path took
	// raw strings (no length/format/normalization) and SetPrimaryEmail (plus
	// the sync_primary_email DB trigger) copied them verbatim back into
	// users.email, re-opening the case-twin hole #250 closed.
	email = strings.ToLower(strings.TrimSpace(email))
	if len(email) > 320 || !strings.Contains(email, "@") || len(email) < 3 {
		return nil, gerr.InvalidArgument("invalid email")
	}

	// Check for duplicate email for this user (case-insensitive to match the
	// normalized storage form).
	existingEmails, err := s.repo.ListUserEmails(ctx, tc.TenantID, userID)
	if err != nil {
		return nil, err
	}
	for _, e := range existingEmails {
		if strings.EqualFold(e.Email, email) {
			return nil, gerr.AlreadyExists("email", email)
		}
	}

	return s.repo.AddUserEmail(ctx, tc.TenantID, userID, email)
}

func (s *IdentityService) RemoveUserEmail(ctx context.Context, userID uuid.UUID, email string) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.RemoveUserEmail(ctx, tc.TenantID, userID, email)
}

func (s *IdentityService) SetPrimaryEmail(ctx context.Context, userID, emailID uuid.UUID) (*domain.UserEmail, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.SetPrimaryEmail(ctx, tc.TenantID, userID, emailID)
}

// --- External Identity Management ---

func (s *IdentityService) ListExternalIdentities(ctx context.Context, userID uuid.UUID) ([]*domain.ExternalIdentity, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.ListExternalIdentities(ctx, tc.TenantID, userID)
}

func (s *IdentityService) LinkExternalIdentity(ctx context.Context, ei *domain.ExternalIdentity) (*domain.ExternalIdentity, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	ei.TenantID = tc.TenantID
	return s.repo.LinkExternalIdentity(ctx, ei)
}

func (s *IdentityService) UnlinkExternalIdentity(ctx context.Context, userID, identityID uuid.UUID) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}
	return s.repo.UnlinkExternalIdentity(ctx, tc.TenantID, userID, identityID)
}

// --- JIT Provisioning for LDAP ---

// isNotFound reports whether err is the repo's "row absent" sentinel rather
// than an infrastructure failure - the fail-closed lookups in
// ProvisionFromLDAP must treat absent as "continue" and everything else as
// abort (#258 R104 follow-up: treating NotFound as failure made every
// first-time LDAP provisioning impossible).
func isNotFound(err error) bool {
	ge, ok := gerr.AsGGIDError(err)
	return ok && ge.Code == gerr.ErrNotFound
}

// sanitizeLDAPUsername (#258 R104) enforces the #255 username charset rule
// on IdP-controlled attributes: strip disallowed runes, fall back to the
// derived local part of the mail attribute when nothing survives, and
// never let an @-bearing or +-prefixed string become a username (those
// route to the email/phone namespaces at login).
func sanitizeLDAPUsername(raw string) string {
	u := strings.ToLower(strings.TrimSpace(raw))
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return -1
	}, u)
	return safe
}

// ProvisionFromLDAP creates a local user record from LDAP attributes.
// Called by the identity LDAP sync service (POST /api/v1/identity/ldap/sync
// and the sync-config test endpoint); the auth service does NOT call this
// (#258 R104 - the old comment claimed an auth-service caller that never
// existed).
func (s *IdentityService) ProvisionFromLDAP(ctx context.Context, result *authprovider.AuthResult) (*domain.User, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, gerr.New(gerr.ErrFailedPrecondition, "missing tenant context")
	}

	// Check if already linked.
	existing, err := s.repo.FindExternalIdentity(ctx, tc.TenantID, "ldap", result.ExternalID)
	if err != nil && !isNotFound(err) {
		return nil, fmt.Errorf("ldap provision: find external identity: %w", err)
	}
	if existing != nil {
		return s.repo.GetUserByID(ctx, tc.TenantID, existing.UserID)
	}

	// Extract attributes.
	// (#258 R104) LDAP attributes are IdP-controlled and were previously
	// taken raw: an @-bearing sAMAccountName re-opened the #255 ambiguous
	// namespace and a mixed-case mail re-opened the #250 case-twin hole
	// (login lowercases identifiers - read/write asymmetry).
	username := getStringAttr(result.Attributes, "sAMAccountName")
	if username == "" {
		username = result.ExternalID
	}
	username = sanitizeLDAPUsername(username)
	email := strings.ToLower(strings.TrimSpace(getStringAttr(result.Attributes, "mail")))
	if username == "" && email != "" {
		// (#258 follow-up) all runes were disallowed - fall back to the
		// sanitized mail local part instead of inserting an empty username.
		username = sanitizeLDAPUsername(strings.SplitN(email, "@", 2)[0])
	}
	if username == "" {
		return nil, gerr.InvalidArgument("ldap provision: no usable username attribute")
	}
	if email != "" && (len(email) > 320 || !strings.Contains(email, "@")) {
		// An unusable mail attribute must not be stored as a verified
		// address; drop it rather than persist garbage (#258).
		email = ""
	}
	displayName := getStringAttr(result.Attributes, "displayName")
	if displayName == "" {
		displayName = getStringAttr(result.Attributes, "cn")
	}

	// Check for duplicate username or email within the tenant (fail-closed
	// on lookup errors, #258 - previously `existing, _ :=` swallowed them).
	dupeUser, err := s.repo.GetUserByUsername(ctx, tc.TenantID, username)
	if err != nil && !isNotFound(err) {
		return nil, fmt.Errorf("ldap provision: username dupe check: %w", err)
	}
	if dupeUser != nil {
		return nil, gerr.AlreadyExists("user", username)
	}
	if email != "" {
		dupeUser, err = s.repo.GetUserByEmail(ctx, tc.TenantID, email)
		if err != nil && !isNotFound(err) {
			return nil, fmt.Errorf("ldap provision: email dupe check: %w", err)
		}
		if dupeUser != nil {
			return nil, gerr.AlreadyExists("email", email)
		}
	}

	user := &domain.User{
		ID:            uuid.New(),
		TenantID:      tc.TenantID,
		Username:      username,
		Email:         email,
		Status:        domain.UserStatusActive,
		EmailVerified: true, // LDAP emails are considered verified
		DisplayName:   displayName,
		Locale:        "en",
		// No PasswordHash — LDAP users authenticate via LDAP
	}

	if err := s.repo.CreateUser(ctx, user); err != nil {
		return nil, fmt.Errorf("create LDAP user: %w", err)
	}

	// Create primary email record via the same funnel the admin path uses
	// (#258 R104 - previously repo.AddUserEmail with the raw string).
	if email != "" {
		pEmail, err := s.AddUserEmail(ctx, user.ID, email)
		if err == nil {
			// (#809 R42) user + email rows exist; losing the primary-email
			// linkage silently breaks every lookup-by-primary-email with no
			// trace. Log it - the funnel rejection branch below already
			// logs, this branch had nothing.
			if _, primErr := s.repo.SetPrimaryEmail(ctx, tc.TenantID, user.ID, pEmail.ID); primErr != nil {
				slog.Warn("ldap provision: failed to set primary email", "error", primErr, "user_id", user.ID)
			} else {
				user.PrimaryEmailID = &pEmail.ID
			}
		} else {
			// Funnel rejection (dupe/format) must not silently strand a user
			// without its primary-email record linkage.
			slog.Warn("ldap provision: primary email record rejected", "error", err, "user_id", user.ID)
		}
	}

	// Link the external identity.
	ei := &domain.ExternalIdentity{
		ID:         uuid.New(),
		TenantID:   tc.TenantID,
		UserID:     user.ID,
		Provider:   "ldap",
		ExternalID: result.ExternalID,
		Metadata:   result.Attributes,
	}
	if _, err := s.repo.LinkExternalIdentity(ctx, ei); err != nil {
		return nil, fmt.Errorf("link LDAP identity: %w", err)
	}

	return user, nil
}

func getStringAttr(attrs map[string]any, key string) string {
	if v, ok := attrs[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// validatePasswordComplexity enforces password strength requirements.
// Mirrors the auth service's validatePassword: 8-64 chars, at least one
// uppercase, one lowercase, and one digit. This ensures all user creation
// paths (direct API, bulk import, admin create) enforce password complexity.
func validatePasswordComplexity(password string) error {
	if len(password) < 8 || len(password) > 64 {
		return gerr.InvalidArgument("password must be 8-64 characters")
	}
	hasUpper, hasLower, hasDigit := false, false, false
	for _, c := range password {
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		}
	}
	if !hasUpper || !hasLower || !hasDigit {
		return gerr.InvalidArgument("password must contain uppercase, lowercase, and a digit")
	}
	return nil
}
