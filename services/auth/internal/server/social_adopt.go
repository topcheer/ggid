package server

// action=adopt at the account choice (R279 part B).
//
// The device may already have a session when the person signs in with a
// provider for the first time: the anonymous one POST /api/v1/auth/anonymous
// started (anonymous.go). Whatever the app wrote under that sub - a game
// save, a draft, a cart - belongs to the person now signing in, so the
// account is not made anew (create) and the person does not type a password
// (bind): the anonymous user becomes the signed-in account, in place, under
// the same id. The proof that the anonymous session is the caller's is its
// access token in the Authorization header, checked the way the service
// checks every bearer (parseTokenFromHeader); the row is then read in the
// tenant of the pending choice and must be a live anonymous user.

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/service"
)

var (
	// ErrAnonymousNotAdoptable: the bearer names no live anonymous user of
	// the tenant - the user does not exist, is deleted, is not active, or
	// is an ordinary account. The account choice answers 401 for it.
	ErrAnonymousNotAdoptable = stderrors.New("not an anonymous device user")

	// ErrIdentityAlreadyLinked: the pending provider identity belongs to a
	// live account other than the anonymous one. The account choice answers
	// 409 already_linked for it, as bind does.
	ErrIdentityAlreadyLinked = stderrors.New("sign-in identity already linked to another account")
)

// anonymousAdopter converts an anonymous device user into the account of a
// provider identity, in one transaction. Nothing is written when it answers
// an error: ErrAnonymousNotAdoptable, service.ErrIdentityConflict (the
// address belongs to another account - what create answers email_taken for)
// or ErrIdentityAlreadyLinked. Production is the pool-backed implementation
// below; tests substitute a fake.
type anonymousAdopter interface {
	AdoptAnonymousUser(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) error
}

// bearerIdentity is who an access token names: its sub, and the tenant_id
// the token carries (uuid.Nil when it carries none).
type bearerIdentity struct {
	userID   uuid.UUID
	tenantID uuid.UUID
}

// anonymousBearerResolver establishes who sent a request from its Bearer
// access token. Production is the service's usual check of the header
// (bearerIdentityOf); tests substitute.
type anonymousBearerResolver func(r *http.Request) (bearerIdentity, error)

// bearerIdentityOf reads the Bearer access token of the request the way the
// service's other handlers do (parseTokenFromHeader: signature, algorithm
// and expiry against the service's key), and names the user it was issued
// for. Whether that user is the tenant's anonymous one is the store's to
// say, from the row: the token's is_anonymous claim only records what was
// true when it was minted.
func (h *Handler) bearerIdentityOf(r *http.Request) (bearerIdentity, error) {
	if h.anonymousBearer != nil {
		return h.anonymousBearer(r)
	}
	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		return bearerIdentity{}, err
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		return bearerIdentity{}, err
	}
	who := bearerIdentity{userID: userID}
	if tid, ok := claims["tenant_id"].(string); ok && tid != "" {
		who.tenantID, err = uuid.Parse(tid)
		if err != nil {
			return bearerIdentity{}, fmt.Errorf("tenant_id claim: %w", err)
		}
	}
	return who, nil
}

// adoptAnonymousUserOf is the test seam, else the pool-backed store; nil
// when there is no database.
func (h *Handler) adoptAnonymousUserOf() anonymousAdopter {
	if h.anonymousAdopter != nil {
		return h.anonymousAdopter
	}
	if h.pool == nil {
		return nil
	}
	return poolAnonymousStore{h: h}
}

// AdoptAnonymousUser turns the anonymous user into the account of the
// provider identity, in place: the same id, anonymous_device_id kept,
// is_anonymous cleared; the address and the name come from the provider
// where it has them, and the address is verified where the provider vouches
// for it, as the account create makes is (createSocialUser). The identity is
// attached the way every account choice attaches it (insertExternalIdentity).
// The anonymous user's refresh tokens are left alone: the device keeps its
// session, now for a signed-in account.
//
// Everything happens in one transaction, so a refusal leaves the anonymous
// user exactly as it was. The row is locked first: two choices racing for
// one anonymous user cannot both convert it.
func (s poolAnonymousStore) AdoptAnonymousUser(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) error {
	tx, err := s.h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var anonymous bool
	var status string
	err = tx.QueryRow(ctx,
		`SELECT is_anonymous, status FROM users
		 WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL
		 FOR UPDATE`, userID, tenantID).Scan(&anonymous, &status)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return ErrAnonymousNotAdoptable
	}
	if err != nil {
		return fmt.Errorf("read the anonymous user: %w", err)
	}
	if !anonymous || status != "active" {
		return ErrAnonymousNotAdoptable
	}

	// The identity can be bound to one user. Bound to a live account other
	// than this one, the sign-in does not continue: the person must not be
	// handed someone else's account, and the identity is not theirs to add.
	if owner, linked, err := externalIdentityOwnerInTx(ctx, tx, tenantID, info); err != nil {
		return err
	} else if linked && owner != userID {
		return ErrIdentityAlreadyLinked
	}

	displayName := info.Name
	if info.Email != "" {
		var taken bool
		err = tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM users
			 WHERE tenant_id = $1 AND email = $2 AND id <> $3 AND deleted_at IS NULL)`,
			tenantID, info.Email, userID).Scan(&taken)
		if err != nil {
			return fmt.Errorf("read the owner of the address: %w", err)
		}
		if taken {
			// The address belongs to an account already: the answer create
			// gives, and for the same reason - it is that account the person
			// has to sign in to.
			return service.ErrIdentityConflict
		}
	}

	// In place. An address the provider did not vouch for stays unverified,
	// and what the provider did not send is kept.
	_, err = tx.Exec(ctx,
		`UPDATE users
		 SET is_anonymous = FALSE,
		     email = CASE WHEN $3 <> '' THEN $3 ELSE email END,
		     display_name = CASE WHEN $4 <> '' THEN $4 ELSE display_name END,
		     email_verified = CASE WHEN $3 <> '' AND $5 THEN TRUE ELSE email_verified END
		 WHERE id = $1 AND tenant_id = $2`,
		userID, tenantID, info.Email, displayName, info.EmailVerified)
	var pgErr *pgconn.PgError
	if stderrors.As(err, &pgErr) && pgErr.Code == "23505" {
		// The address was taken between the check above and this write.
		return service.ErrIdentityConflict
	}
	if err != nil {
		return fmt.Errorf("convert the anonymous user: %w", err)
	}
	if err := insertExternalIdentity(ctx, tx, userID, info); err != nil {
		return fmt.Errorf("insert external identity: %w", err)
	}
	return tx.Commit(ctx)
}

// adoptAtProvision is action=adopt of handleSocialProvision (social_linking.go).
func (h *Handler) adoptAtProvision(w http.ResponseWriter, r *http.Request, st *socialState, state string) {
	// The anonymous session is the caller's proof, and the store checks the
	// row in the tenant of the pending choice (AdoptAnonymousUser). A token of
	// another tenant is refused without a read. The state entry stays until
	// the account is converted or the choice is refused for good (the 409s):
	// a 401 - an expired access token, the wrong session - is fixed by
	// refreshing the session, and the person must not have to sign in with
	// the provider again for that.
	who, err := h.bearerIdentityOf(r)
	if err != nil || (who.tenantID != uuid.Nil && who.tenantID != st.TenantID) {
		writeProvisionError(w, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		return
	}
	adopter := h.adoptAnonymousUserOf()
	if adopter == nil {
		writeProvisionError(w, http.StatusServiceUnavailable, "server_error", "service temporarily unavailable")
		return
	}
	// The request context already names the tenant of the pending choice
	// (handleSocialProvision), as the other choices get it.
	if err := adopter.AdoptAnonymousUser(r.Context(), st.TenantID, who.userID, st.PendingIdentity); err != nil {
		switch {
		case stderrors.Is(err, ErrAnonymousNotAdoptable):
			writeProvisionError(w, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		case stderrors.Is(err, service.ErrIdentityConflict):
			socialStates.Delete(state)
			writeProvisionError(w, http.StatusConflict, "email_taken", "an account with this email already exists")
		case stderrors.Is(err, ErrIdentityAlreadyLinked):
			socialStates.Delete(state)
			writeProvisionError(w, http.StatusConflict, "already_linked", "this sign-in identity is already linked to another account")
		default:
			slog.Error("social linking: adopt the anonymous account", "provider", st.Provider, "err", err)
			writeProvisionError(w, http.StatusInternalServerError, "server_error", "failed to adopt the anonymous account")
		}
		return
	}
	socialStates.Delete(state)
	h.publishAnonymousAdopted(st.TenantID, who.userID, st.Provider, clientIP(r), r.UserAgent())
	slog.Info("social linking: anonymous account adopted after prompt", "provider", st.Provider, "tenant_id", st.TenantID)
	h.finishSocialProvision(w, r, st, who.userID)
}

// publishAnonymousAdopted records the adoption in the audit trail, through
// the path the anonymous.* events of part A take.
func (h *Handler) publishAnonymousAdopted(tenantID, userID uuid.UUID, provider, ip, userAgent string) {
	var pub interface{ PublishAsync(audit.Event) }
	if h.anonymousAuditSink != nil {
		pub = h.anonymousAuditSink
	} else if h.auditPublisher != nil {
		pub = h.auditPublisher
	}
	if pub == nil {
		return
	}
	ev := audit.NewEvent("anonymous.adopted", "success", tenantID, userID)
	ev.ResourceType = "auth"
	ev.IPAddress = ip
	ev.UserAgent = userAgent
	ev.Metadata = map[string]any{"provider": provider}
	pub.PublishAsync(ev)
}

// compile-time: the pool store is the production anonymousAdopter.
var _ anonymousAdopter = poolAnonymousStore{}
