package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/social"
)

// What becomes of a person's Sign in with Apple authorization when the
// account is deleted.
//
// Apple asks an app that lets an account be deleted to take back the tokens
// it was given for that person (App Store guideline 5.1.1(v)). The service
// does it for the app, with the one thing Apple accepts for it: a refresh
// token issued for that app's Apple client. The service stores no Apple
// token, so it uses the one of an exchange made for this request:
//
//   - a deletion proven with Apple's sheet exchanged a fresh code, and Apple
//     issued a refresh token with it - for the very app the person is
//     deleting through;
//   - a deletion proven with a password carried no exchange, so its
//     authorization can be taken back only when the client sends an
// apple_code beside the password (the service then checks, as for the
//     proof, that the Apple identity is the account's own).
//
// What the request does not carry cannot be revoked: the authorization then
// stands until the person stops it in their Apple Account settings. That is
// recorded, so it can be counted.
//
// The asking happens after the account is deleted, on a clock of its own. It
// used to happen before, on the request's clock, which let a provider that
// does not answer keep the account alive: the gateway gave the request up
// (it answers 502 after a few seconds), the cancellation reached the deletion
// statements, and the account stayed - its sessions revoked, nothing deleted
// (seen on the local run, 2026-12-12). Erasure is the person's right and
// does not depend on Apple answering. A failure is recorded and nothing
// else: the account's own tokens are dead by then, and nothing of the account
// is left for the authorization to open.

// socialGrantAction is the audit event's action.
const socialGrantAction = "user.social_grant.revoke"

// Why an authorization still stands. The audit event's result can only say
// "failure" (the database takes success, failure or denied and nothing else:
// event_result in the migrations), so this is where the difference is.
const (
	// socialGrantNoCode: the deletion was proven with a password alone, and
	// nothing was exchanged for the request.
	socialGrantNoCode = "no_code"
	// socialGrantNoToken: the connector issued no refresh token, or cannot
	// revoke.
	socialGrantNoToken = "no_token"
	// socialGrantRefused: Apple refused, for good.
	socialGrantRefused = "refused"
	// socialGrantUnreachable: Apple did not answer.
	socialGrantUnreachable = "unreachable"
)

// socialGrantOutcome is what became of the authorization. record says whether
// it goes to the audit trail: nothing does when no Sign in with Apple
// identity belonged to the account.
type socialGrantOutcome struct {
	record bool
	// result is what the audit event says: "success", or "failure".
	result string
	// reason is why an authorization still stands (one of the above).
	reason string
	// client is the Apple client the token was issued for, when a code was
	// exchanged for the request.
	client string
}

// socialGrantAnswerWait is how long the deletion's answer waits for the first
// ask. With Apple answering - as it does nearly always - the authorization is
// taken back before the person is told their account is gone. Past it the
// answer is written and the asking goes on by itself. A variable so that a
// test can make it short.
var socialGrantAnswerWait = time.Second

// socialGrantAttemptTimeout bounds one call to Apple. A variable so that a
// test can make the wait short.
var socialGrantAttemptTimeout = 3 * time.Second

// socialGrantRetryWaits is how long to wait before asking Apple again when
// it did not answer. A variable so that tests do not wait.
var socialGrantRetryWaits = []time.Duration{250 * time.Millisecond, 750 * time.Millisecond}

// socialGrantFinishBudget bounds the asking that goes on after the answer was
// written, so that it can never pile up.
const socialGrantFinishBudget = 10 * time.Second

// socialGrantPending is what a deletion still has to do about the person's
// Sign in with Apple authorization. It is read before the deletion
// statements, which remove the identity it asks about.
type socialGrantPending struct {
	userUUID, tenantUUID uuid.UUID
	// grant is what the proof holds (see appleDeletionGrant).
	grant *appleDeletionGrant
	// standing is set when the account has a Sign in with Apple identity and
	// the request carries nothing to take its authorization back with.
	standing bool
}

// socialGrantPendingOf says what the deletion has to do. It answers nil when
// there is nothing to do and nothing to record: no apple_code was sent, and
// the account has no Sign in with Apple identity.
func (h *Handler) socialGrantPendingOf(ctx context.Context, userUUID, tenantUUID uuid.UUID, grant *appleDeletionGrant) *socialGrantPending {
	if grant != nil {
		return &socialGrantPending{userUUID: userUUID, tenantUUID: tenantUUID, grant: grant}
	}
	if !h.accountHasAppleIdentity(ctx, userUUID, tenantUUID) {
		return nil
	}
	slog.Warn("Account deletion: the account has a Sign in with Apple identity and the request carries no Apple code, so its authorization is left standing",
		"user_id", userUUID)
	return &socialGrantPending{userUUID: userUUID, tenantUUID: tenantUUID, standing: true}
}

// revokeSocialGrantAfterDeletion takes the person's Sign in with Apple
// authorization back, now that the account is gone. It returns a function
// that ends when the outcome is recorded; a caller answering a request does
// not wait for it.
func (h *Handler) revokeSocialGrantAfterDeletion(ctx context.Context, p *socialGrantPending) (settled func()) {
	if p.grant == nil || !p.grant.canRevoke() {
		outcome := socialGrantOutcome{record: true, result: "failure", reason: socialGrantNoCode}
		if p.grant != nil {
			// Proven with Apple, but nothing to take the authorization back with.
			outcome.reason, outcome.client = socialGrantNoToken, p.grant.appID
		}
		h.publishSocialGrantEvent(outcome, p.userUUID, p.tenantUUID)
		return func() {}
	}

	// The request's clock does not govern the asking: whoever gave the request
	// up must not be able to cut it short.
	base := context.WithoutCancel(ctx)
	first, cancel := context.WithTimeout(base, socialGrantAnswerWait)
	err := h.revokeSocialGrantOnce(first, p.grant)
	cancel()
	if outcome, done := socialGrantSettled(err, p.grant.appID); done {
		h.socialGrantLogged(outcome, p.userUUID, err)
		h.publishSocialGrantEvent(outcome, p.userUUID, p.tenantUUID)
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		finish, cancel := context.WithTimeout(base, socialGrantFinishBudget)
		defer cancel()
		h.publishSocialGrantEvent(h.askSocialGrant(finish, p.userUUID, p.grant, err), p.userUUID, p.tenantUUID)
	}()
	return func() { <-done }
}

// askSocialGrant asks Apple until the authorization is taken back, refused
// for good, or the waits run out. last is what an earlier ask answered; nil
// makes the first ask here.
func (h *Handler) askSocialGrant(ctx context.Context, userUUID uuid.UUID, grant *appleDeletionGrant, last error) socialGrantOutcome {
	err := last
	if err == nil {
		err = h.revokeSocialGrantOnce(ctx, grant)
	}
	for _, wait := range socialGrantRetryWaits {
		if _, done := socialGrantSettled(err, grant.appID); done {
			break
		}
		slog.Warn("Account deletion: Apple did not take the authorization back, asking again",
			"user_id", userUUID, "error", err)
		if sleepContext(ctx, wait) != nil {
			break
		}
		err = h.revokeSocialGrantOnce(ctx, grant)
	}
	outcome, done := socialGrantSettled(err, grant.appID)
	if !done {
		outcome = socialGrantOutcome{record: true, result: "failure", reason: socialGrantUnreachable, client: grant.appID}
	}
	h.socialGrantLogged(outcome, userUUID, err)
	return outcome
}

// socialGrantSettled maps what Apple answered to an outcome, and says whether
// it is settled: only another ask can change the rest.
func socialGrantSettled(err error, client string) (socialGrantOutcome, bool) {
	switch {
	case err == nil:
		return socialGrantOutcome{record: true, result: "success", client: client}, true
	case errors.Is(err, social.ErrRevokeRejected):
		return socialGrantOutcome{record: true, result: "failure", reason: socialGrantRefused, client: client}, true
	}
	return socialGrantOutcome{}, false
}

// socialGrantLogged says in the log what became of the authorization.
func (h *Handler) socialGrantLogged(o socialGrantOutcome, userUUID uuid.UUID, err error) {
	switch {
	case o.result == "success":
		slog.Info("Account deletion: the Sign in with Apple authorization was taken back", "user_id", userUUID)
	case o.reason == socialGrantRefused:
		slog.Error("Account deletion: Apple refused to take the authorization back; the account is deleted all the same",
			"user_id", userUUID, "error", err)
	default:
		slog.Error("Account deletion: Apple could not be asked to take the authorization back; the account is deleted all the same",
			"user_id", userUUID, "error", err)
	}
}

// revokeSocialGrantOnce is one attempt, on its own deadline: a provider that
// does not answer must not hold anything for as long as its caller lives.
func (h *Handler) revokeSocialGrantOnce(ctx context.Context, grant *appleDeletionGrant) error {
	attempt, cancel := context.WithTimeout(ctx, socialGrantAttemptTimeout)
	defer cancel()
	return grant.revoker.RevokeRefreshToken(attempt, grant.tokens.RefreshToken, grant.appID)
}

// socialGrantEvent is the audit event of an outcome. It names no one and no
// address: it is written for an account being erased, and says only what
// became of its Apple authorization.
func socialGrantEvent(o socialGrantOutcome, userUUID, tenantUUID uuid.UUID) audit.Event {
	event := audit.NewEvent(socialGrantAction, o.result, tenantUUID, userUUID)
	metadata := map[string]any{"provider": "apple"}
	if o.reason != "" {
		metadata["reason"] = o.reason
	}
	if o.client != "" {
		metadata["client"] = o.client
	}
	event.Metadata = metadata
	return event
}

// publishSocialGrantEvent writes the outcome to the audit trail.
func (h *Handler) publishSocialGrantEvent(o socialGrantOutcome, userUUID, tenantUUID uuid.UUID) {
	if !o.record || h.auditPublisher == nil {
		return
	}
	h.auditPublisher.PublishAsync(socialGrantEvent(o, userUUID, tenantUUID))
}

// accountHasAppleIdentity reports whether the account has a linked Sign in
// with Apple identity. A lookup that fails answers false: it only decides
// whether an event is written.
func (h *Handler) accountHasAppleIdentity(ctx context.Context, userUUID, tenantUUID uuid.UUID) bool {
	if h.pool == nil {
		return false
	}
	tx, err := h.beginTenantTx(ctx, tenantUUID)
	if err != nil {
		slog.Warn("Account deletion: could not look for a Sign in with Apple identity", "user_id", userUUID, "error", err)
		return false
	}
	defer tx.Rollback(ctx)
	var has bool
	err = tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM user_external_identities WHERE user_id = $1 AND provider = 'apple')`,
		userUUID).Scan(&has)
	if err != nil {
		slog.Warn("Account deletion: could not read whether the account has a Sign in with Apple identity", "user_id", userUUID, "error", err)
		return false
	}
	return has
}

// sleepContext waits, or ends early when the caller is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
