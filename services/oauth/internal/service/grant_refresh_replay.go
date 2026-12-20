package service

// grant_refresh_replay.go - the refresh replay grace: one bounded exception
// to the reuse response of the refresh grant (RFC 6749 §10.4).
//
// Rotation makes a refresh token single-use: the server consumes it and
// answers with its successor. When that answer never reaches the client (a
// timeout, a network drop, a handover between networks) the client still
// holds the spent token, and its retry looked exactly like theft: the family
// was revoked and the user was signed out over a network fault.
//
// The grace: a token that a rotation consumed at most refreshReuseGrace ago
// is accepted ONE more time, by the client it was issued to (step 4b) and in
// a session that is still live (step 4c). The client gets a fresh pair; the
// successor of the lost rotation is revoked, so the chain keeps a single
// live token. What stays theft, exactly as before:
//
//   - a second replay of the same token (the claim is atomic: one winner),
//   - a replay outside the window (the database's clock decides),
//   - a token no rotation consumed - revoked on logout (RFC 7009 sets used
//     too, but never used_at) or swept with its family,
//   - a family already flagged as stolen, or a registry that cannot say,
//   - a record without an ID to root a family, or a repository without the
//     claim.
//
// Who else gains: somebody who stole the spent token and replays it inside
// the window gets one pair as well. The stolen-from client's successor is
// revoked by the same step, so its next refresh raises the theft response
// and ends both. Every accepted replay is logged as such.

import (
	"context"
	"log/slog"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// replayFamily reports whether the spent token may be replayed at all and,
// if so, the family the replay acts on; the empty family means no.
func (s *OAuthService) replayFamily(ctx context.Context, record *domain.RefreshTokenRecord) string {
	familyID, ok := s.replayCandidate(record)
	if !ok || !s.familyNotStolen(ctx, familyID) {
		return ""
	}
	return familyID
}

// replayCandidate is the family a replay would act on, when the token may be
// replayed at all: the grace is on, a rotation consumed the token, and the
// repository can both claim and revoke. The family is resolved the way the
// rotation resolves it (grant_refresh.go, step 7a): a token without a family
// - every token the authorization-code grant issues - roots one at its own ID
// when it first rotates, and that is the family its successor belongs to.
func (s *OAuthService) replayCandidate(record *domain.RefreshTokenRecord) (string, bool) {
	familyID := record.FamilyID
	if familyID == "" && record.ID != uuid.Nil {
		familyID = record.ID.String()
	}
	_, canClaim := s.tokenRepo.(RefreshReplayClaimer)
	_, canRevoke := s.tokenRepo.(FamilyRevoker)
	if s.refreshReuseGrace <= 0 || !record.Used || familyID == "" || !canClaim || !canRevoke {
		return "", false
	}
	return familyID, true
}

// familyNotStolen: a family already judged stolen gets no second chance, and
// a registry that cannot answer decides against the replay.
func (s *OAuthService) familyNotStolen(ctx context.Context, familyID string) bool {
	if s.tokenFamilyStore == nil {
		return true
	}
	family, err := s.tokenFamilyStore.GetFamily(ctx, familyID)
	if err != nil {
		slog.Warn("oauth: refresh replay refused - family registry unreadable",
			"family_id", familyID, "err", err)
		return false
	}
	stolen, _ := family["theft_detected"].(bool)
	return !stolen
}

// acceptRefreshReplay decides the one exception of step 5 of RefreshToken
// and performs it: it claims the token for exactly one replay and revokes the
// successor of the rotation whose answer was lost. It answers true when the
// caller must go on issuing; false when the caller must answer theft as it
// always did; an error only for a failure the client may retry.
func (s *OAuthService) acceptRefreshReplay(ctx context.Context, tenantID uuid.UUID, record *domain.RefreshTokenRecord, tokenHash string) (bool, error) {
	familyID := s.replayFamily(ctx, record)
	if familyID == "" {
		return false, nil
	}
	// The claim is the window: one statement, the database's clock, exactly
	// one winner.
	claimed, usedAt, err := s.tokenRepo.(RefreshReplayClaimer).
		ClaimRefreshReplay(ctx, tenantID, tokenHash, s.refreshReuseGrace)
	if err != nil {
		return false, errors.Internal("refresh replay claim failed", err)
	}
	if !claimed {
		return false, nil
	}
	// The successor of the lost rotation must not live next to the pair this
	// replay issues. Narrow on purpose: revokeFamily's ladder would escalate
	// a failure here to every user of the client.
	if err := s.tokenRepo.(FamilyRevoker).RevokeRefreshTokensByFamily(ctx, tenantID, familyID); err != nil {
		slog.Error("oauth: refresh replay - revoking the lost rotation's successor failed, no pair issued",
			"tenant_id", tenantID, "family_id", familyID, "err", err)
		return false, errors.Internal("refresh replay handling failed", err)
	}
	slog.Warn("oauth: refresh token replay accepted - the answer to its rotation never reached the client",
		"tenant_id", tenantID, "user_id", record.UserID, "family_id", familyID,
		"session_id", record.SessionID, "age_ms", time.Since(usedAt).Milliseconds(),
		"grace_ms", s.refreshReuseGrace.Milliseconds())
	return true, nil
}
