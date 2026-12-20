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
//   - a family that holds no live token any more: whatever revoked the
//     successor (a logout of every session, a sweep, the theft response)
//     happened after the rotation, so there is no lost answer to make good,
//   - a successor that was rotated since - the client went on; it did not
//     lose the answer,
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

// acceptedReplay is what step 5 hands the rest of the grant when a replay
// was accepted.
type acceptedReplay struct {
	// familyID is the family the replay acts in - the one the rotation acts in.
	familyID string
	// lostSuccessor is the successor of the lost rotation as the family
	// registry knows it; empty when the registry has no entry for it.
	lostSuccessor string
}

// replayCandidate is the family a replay would act on, when the token may be
// replayed at all: the grace is on, a rotation consumed the token, and the
// repository can claim, revoke and count. The family is resolved the way the
// rotation resolves it (grant_refresh.go, step 7a): a row without a family -
// one written before families were tracked; every token issued today carries
// its family from the start - roots one at its own ID when it rotates, and
// that is the family its successor belongs to.
func (s *OAuthService) replayCandidate(record *domain.RefreshTokenRecord) (string, bool) {
	familyID := record.FamilyID
	if familyID == "" && record.ID != uuid.Nil {
		familyID = record.ID.String()
	}
	_, canClaim := s.tokenRepo.(RefreshReplayClaimer)
	_, canRevoke := s.tokenRepo.(FamilyRevoker)
	_, canCount := s.tokenRepo.(FamilyLiveness)
	if s.refreshReuseGrace <= 0 || !record.Used || familyID == "" || !canClaim || !canRevoke || !canCount {
		return "", false
	}
	return familyID, true
}

// familyRecord reads the family's registry record. ok is false when there is
// no registry or it cannot answer, and a registry that cannot answer decides
// against the replay.
//
// With no registry at all the replay is decided by the database alone: the
// window, one claim, a live successor, one live token afterwards. What cannot
// be told then is that the client already rotated the successor (that is read
// from the registry below), so such a replay is the one the owner accepted:
// a pair for whoever presents the spent token inside the window.
func (s *OAuthService) familyRecord(ctx context.Context, familyID string) (map[string]any, bool) {
	if s.tokenFamilyStore == nil {
		return nil, true
	}
	family, err := s.tokenFamilyStore.GetFamily(ctx, familyID)
	if err != nil {
		slog.Warn("oauth: refresh replay refused - family registry unreadable",
			"family_id", familyID, "err", err)
		return nil, false
	}
	return family, true
}

// tokenEntry is the registry's entry for one token of a family, or nil.
func tokenEntry(family map[string]any, tokenID string) map[string]any {
	if tokenID == "" {
		return nil
	}
	tokens, _ := family["tokens"].([]any)
	for _, t := range tokens {
		if entry, ok := t.(map[string]any); ok {
			if id, _ := entry["token_id"].(string); id == tokenID {
				return entry
			}
		}
	}
	return nil
}

// acceptRefreshReplay decides the one exception of step 5 of RefreshToken
// and performs it: it claims the token for exactly one replay and revokes the
// successor of the rotation whose answer was lost. It answers an
// acceptedReplay when the caller must go on issuing; nil when the caller must
// answer theft as it always did; an error only for a failure the client may
// retry.
func (s *OAuthService) acceptRefreshReplay(ctx context.Context, tenantID uuid.UUID, record *domain.RefreshTokenRecord, tokenHash string) (*acceptedReplay, error) {
	familyID, ok := s.replayCandidate(record)
	if !ok {
		return nil, nil
	}
	family, ok := s.familyRecord(ctx, familyID)
	if !ok {
		return nil, nil
	}
	if stolen, _ := family["theft_detected"].(bool); stolen {
		return nil, nil
	}
	// The claim is the window: one statement, the database's clock, exactly
	// one winner, and only while the family still holds the lost successor.
	claimed, usedAt, err := s.tokenRepo.(RefreshReplayClaimer).
		ClaimRefreshReplay(ctx, tenantID, tokenHash, familyID, s.refreshReuseGrace)
	if err != nil {
		slog.Error("oauth: refresh replay - the claim failed, answering as before the grace",
			"tenant_id", tenantID, "family_id", familyID, "err", err)
		return nil, errors.Internal("refresh replay claim failed", err)
	}
	if !claimed {
		return nil, nil
	}
	// The chain must not have gone on: a successor the registry shows as
	// rotated was used by a client that did receive the rotation's answer.
	lost, _ := tokenEntry(family, record.ID.String())["rotated_to"].(string)
	if status, _ := tokenEntry(family, lost)["status"].(string); status == "rotated" {
		slog.Warn("oauth: refresh replay refused after the claim - the rotation's successor was rotated since",
			"tenant_id", tenantID, "user_id", record.UserID, "family_id", familyID, "successor", lost)
		return nil, nil
	}
	// The successor of the lost rotation must not live next to the pair this
	// replay issues. Narrow on purpose: revokeFamily's ladder would escalate
	// a failure here to every user of the client.
	if err := s.tokenRepo.(FamilyRevoker).RevokeRefreshTokensByFamily(ctx, tenantID, familyID); err != nil {
		slog.Error("oauth: refresh replay - revoking the lost rotation's successor failed, no pair issued",
			"tenant_id", tenantID, "family_id", familyID, "err", err)
		return nil, errors.Internal("refresh replay handling failed", err)
	}
	slog.Warn("oauth: refresh token replay accepted - the answer to its rotation never reached the client",
		"tenant_id", tenantID, "user_id", record.UserID, "family_id", familyID,
		"session_id", record.SessionID, "age_ms", time.Since(usedAt).Milliseconds(),
		"grace_ms", s.refreshReuseGrace.Milliseconds())
	return &acceptedReplay{familyID: familyID, lostSuccessor: lost}, nil
}

// liveTokensInFamily is how many live refresh tokens the family holds - the
// repository was asked whether it can count before the replay was accepted.
func (s *OAuthService) liveTokensInFamily(ctx context.Context, tenantID uuid.UUID, familyID string) (int, error) {
	counter, ok := s.tokenRepo.(FamilyLiveness)
	if !ok {
		return 0, errors.Internal("token repository cannot count the family's live tokens", nil)
	}
	return counter.CountLiveRefreshTokensByFamily(ctx, tenantID, familyID)
}
