package service

import (
	"context"
	"strings"
	"testing"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/google/uuid"
)

// The refresh replay grace (grant_refresh_replay.go), end to end through
// RefreshToken with the real in-memory repositories: exactly one replay of a
// token a rotation consumed moments ago gets a fresh pair; every other
// presentation of a used or revoked token is the theft response it always was.

// registryFamilyStore mirrors the production family registry's record
// (PGTokenFamilyStore): a list of tokens with a status, where a second
// rotation of one token flags theft. A fake without that rule let the replay
// register the spent token twice and pass, while the production store would
// have killed every pair the grace issued.
type registryFamilyStore struct {
	family map[string]map[string]any
	marks  int
}

func newRegistryFamilyStore() *registryFamilyStore {
	return &registryFamilyStore{family: map[string]map[string]any{}}
}

func (g *registryFamilyStore) record(familyID string) map[string]any {
	data, ok := g.family[familyID]
	if !ok {
		data = map[string]any{"family_id": familyID, "tokens": []any{}, "theft_detected": false}
		g.family[familyID] = data
	}
	return data
}

func (g *registryFamilyStore) RegisterRotation(_ context.Context, familyID, oldTokenID, newTokenID string) error {
	data := g.record(familyID)
	tokens, _ := data["tokens"].([]any)
	found := false
	for i, t := range tokens {
		entry, ok := t.(map[string]any)
		if !ok || entry["token_id"] != oldTokenID {
			continue
		}
		if entry["status"] == "rotated" {
			data["theft_detected"] = true
		}
		entry["status"], entry["rotated_to"] = "rotated", newTokenID
		tokens[i], found = entry, true
		break
	}
	if !found {
		tokens = append(tokens, map[string]any{"token_id": oldTokenID, "status": "rotated", "rotated_to": newTokenID})
	}
	data["tokens"] = append(tokens, map[string]any{"token_id": newTokenID, "status": "active"})
	return nil
}

func (g *registryFamilyStore) MarkTheft(_ context.Context, familyID string) error {
	g.record(familyID)["theft_detected"] = true
	g.marks++
	return nil
}

func (g *registryFamilyStore) GetFamily(_ context.Context, familyID string) (map[string]any, error) {
	return g.record(familyID), nil
}

// flagged reports whether the family is marked stolen.
func (g *registryFamilyStore) flagged(familyID string) bool {
	stolen, _ := g.record(familyID)["theft_detected"].(bool)
	return stolen
}

// activeTokens are the ids of the family's tokens the registry shows as active.
func (g *registryFamilyStore) activeTokens(familyID string) []string {
	var ids []string
	tokens, _ := g.record(familyID)["tokens"].([]any)
	for _, t := range tokens {
		entry, ok := t.(map[string]any)
		if !ok || entry["status"] != "active" {
			continue
		}
		if id, ok := entry["token_id"].(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// graceRig is a service over the real in-memory repositories, one client.
type graceRig struct {
	svc     *OAuthService
	clients *repository.MemoryClientRepository
	repo    *repository.MemoryIDTokenRepository
	fam     *registryFamilyStore
	client  *domain.OAuthClient
}

func newGraceRig(t *testing.T, grace time.Duration) *graceRig {
	t.Helper()
	repo := repository.NewMemoryIDTokenRepository()
	return newGraceRigOver(t, grace, repo, repo)
}

// newGraceRigOver builds the rig over a given token repository and the
// in-memory repository it reads tokens back through - the same one, unless the
// service got a wrapper that injects events into it.
func newGraceRigOver(t *testing.T, grace time.Duration, repo repository.IDTokenRepository, inner *repository.MemoryIDTokenRepository) *graceRig {
	t.Helper()
	clients := repository.NewMemoryClientRepository()
	svc := NewOAuthService(clients, repository.NewMemoryCodeRepository(), repo, newMockKeyProvider(), "https://test.ggid.dev")
	fam := newRegistryFamilyStore()
	svc.SetTokenFamilyStore(fam)
	svc.SetRefreshReuseGrace(grace)
	c := &domain.OAuthClient{
		ID:         uuid.New(),
		TenantID:   testTenantID,
		ClientID:   "gcid-replay-" + uuid.NewString()[:8],
		Name:       "Replay Grace",
		Type:       domain.ClientTypePublic,
		GrantTypes: []string{"authorization_code", "refresh_token"},
		Enabled:    true,
	}
	if err := clients.CreateClient(context.Background(), c); err != nil {
		t.Fatalf("create client: %v", err)
	}
	return &graceRig{svc: svc, clients: clients, repo: inner, fam: fam, client: c}
}

// addClient registers one more client on the rig.
func (g *graceRig) addClient(t *testing.T) *domain.OAuthClient {
	t.Helper()
	c := &domain.OAuthClient{
		ID: uuid.New(), TenantID: testTenantID, ClientID: "gcid-replay-" + uuid.NewString()[:8],
		Name: "Replay Grace (other)", Type: domain.ClientTypePublic,
		GrantTypes: []string{"authorization_code", "refresh_token"}, Enabled: true,
	}
	if err := g.clients.CreateClient(context.Background(), c); err != nil {
		t.Fatalf("create client: %v", err)
	}
	return c
}

// seed stores one unused refresh token issued to the rig's client, already
// in a family of its own - what every token is after its first rotation. It
// returns the token.
func (g *graceRig) seed(t *testing.T, name string) string {
	t.Helper()
	return g.seedRecord(t, name, "fam-"+uuid.NewString(), uuid.New())
}

// seedFor stores one unused refresh token of a given family for a given user.
func (g *graceRig) seedFor(t *testing.T, name, familyID string, userID uuid.UUID) string {
	t.Helper()
	return g.seedRecord(t, name, familyID, userID)
}

// seedRoot stores one unused refresh token WITHOUT a family on its row - a
// row written before families were tracked (every token issued today carries
// its family from the start). Its first rotation roots a family at its ID.
func (g *graceRig) seedRoot(t *testing.T, name string) string {
	t.Helper()
	return g.seedRecord(t, name, "", uuid.New())
}

func (g *graceRig) seedRecord(t *testing.T, name, familyID string, userID uuid.UUID) string {
	t.Helper()
	token := "rt-" + name + "-" + uuid.NewString()
	err := g.repo.StoreRefreshToken(context.Background(), &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: testTenantID, ClientID: g.client.ID, UserID: userID,
		TokenHash: hashTokenSHA256(token), Scope: []string{"openid", "profile"}, FamilyID: familyID,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("store %s: %v", name, err)
	}
	return token
}

func (g *graceRig) refresh(token string) (*TokenResponse, error) {
	return g.svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID: testTenantID, RefreshToken: token, ClientID: g.client.ClientID})
}

func (g *graceRig) refreshAs(token, clientID string) (*TokenResponse, error) {
	return g.svc.RefreshToken(context.Background(), &RefreshTokenRequest{
		TenantID: testTenantID, RefreshToken: token, ClientID: clientID})
}

// record reads a token's row back.
func (g *graceRig) record(t *testing.T, token string) *domain.RefreshTokenRecord {
	t.Helper()
	rec, err := g.repo.GetRefreshToken(context.Background(), testTenantID, hashTokenSHA256(token))
	if err != nil || rec == nil {
		t.Fatalf("token %q... is not in the repository (err %v)", token[:12], err)
	}
	return rec
}

// rotate does one ordinary rotation and returns the successor.
func (g *graceRig) rotate(t *testing.T, token string) string {
	t.Helper()
	resp, err := g.refresh(token)
	if err != nil {
		t.Fatalf("rotation of %q...: %v", token[:12], err)
	}
	if resp.RefreshToken == "" || resp.RefreshToken == token {
		t.Fatalf("rotation of %q... did not hand out a new refresh token", token[:12])
	}
	return resp.RefreshToken
}

func refused(err error) bool {
	gerr, ok := ggiderrors.AsGGIDError(err)
	return ok && gerr.Code == ggiderrors.ErrUnauthenticated
}

// replayOK performs the one permitted replay and returns the fresh token.
func (g *graceRig) replayOK(t *testing.T, token string) string {
	t.Helper()
	resp, err := g.refresh(token)
	if err != nil {
		t.Fatalf("the first replay inside the window must get a fresh pair: %v", err)
	}
	if resp.RefreshToken == "" || resp.AccessToken == "" {
		t.Fatalf("the replay issued no pair")
	}
	return resp.RefreshToken
}

// assertRegistryAfterReplay checks the family registry the way the production
// store would hold it: not stolen, exactly one active token - the replay's -
// and the lost successor shown as rotated into it.
func (g *graceRig) assertRegistryAfterReplay(t *testing.T, familyID, lostToken, freshToken string) {
	t.Helper()
	if g.fam.flagged(familyID) {
		t.Fatal("the registry flags the family stolen after an accepted replay (the production store would kill the pair)")
	}
	freshID := g.record(t, freshToken).ID.String()
	if active := g.fam.activeTokens(familyID); len(active) != 1 || active[0] != freshID {
		t.Errorf("the registry shows %v as the family's active tokens, want exactly the replay's %s", active, freshID)
	}
	lostID := g.record(t, lostToken).ID.String()
	tokens, _ := g.fam.record(familyID)["tokens"].([]any)
	rotatedInto := ""
	for _, tk := range tokens {
		if e, ok := tk.(map[string]any); ok && e["token_id"] == lostID {
			rotatedInto, _ = e["rotated_to"].(string)
		}
	}
	if rotatedInto != freshID {
		t.Errorf("the registry shows the lost successor rotated into %q, want the replay's %s", rotatedInto, freshID)
	}
}

// The one exception: the answer to a rotation never reached the client, it
// presents the spent token again inside the window, and gets a fresh pair.
// The successor of the lost rotation does not live next to it.
func TestRefreshReplay_FirstReplayInsideTheWindowGetsAFreshPair(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	family := rig.record(t, t0).FamilyID
	t1 := rig.rotate(t, t0) // the rotation whose answer is "lost"

	t2 := rig.replayOK(t, t0)
	if t2 == t1 || t2 == t0 {
		t.Errorf("the replay must hand out a new token, got one it has seen before")
	}

	lost, fresh := rig.record(t, t1), rig.record(t, t2)
	if !lost.Revoked {
		t.Errorf("the successor of the lost rotation still lives: revoked = false")
	}
	if fresh.FamilyID != family {
		t.Errorf("the replay's pair left the family: %q vs %q", fresh.FamilyID, family)
	}
	if fresh.Used || fresh.Revoked || fresh.UsedAt != nil {
		t.Errorf("the replay's pair is not a live, unused token: used=%v revoked=%v usedAt=%v", fresh.Used, fresh.Revoked, fresh.UsedAt)
	}
	if rig.fam.marks != 0 {
		t.Errorf("a lost answer was treated as theft: MarkTheft called %d time(s)", rig.fam.marks)
	}
	if rig.record(t, t0).ReplayedAt == nil {
		t.Error("the replayed token does not record the accepted replay")
	}
	rig.assertRegistryAfterReplay(t, family, t1, t2)
	// And the fresh pair is an ordinary one.
	rig.rotate(t, t2)
}

// A row without a family on its first rotation - the one that roots the
// family at the token's own ID. Rows written before families were tracked
// still refresh, so the grace must cover them.
func TestRefreshReplay_RootTokenOfANewFamily(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seedRoot(t, "t0")
	t1 := rig.rotate(t, t0) // the rotation whose answer is "lost"
	root := rig.record(t, t0).ID.String()
	if got := rig.record(t, t1).FamilyID; got != root {
		t.Fatalf("the first rotation roots the family at the old token's ID: got %q, want %q", got, root)
	}

	t2 := rig.replayOK(t, t0)
	if got := rig.record(t, t2).FamilyID; got != root {
		t.Errorf("the replay's pair is not in the family: %q, want %q", got, root)
	}
	if !rig.record(t, t1).Revoked {
		t.Error("the successor of the lost rotation still lives")
	}
	rig.assertRegistryAfterReplay(t, root, t1, t2)
	if _, err := rig.refresh(t0); err == nil {
		t.Error("the root token was replayed twice")
	}
}

// Exactly one: the second presentation of the spent token is theft again, and
// it takes the pair the replay issued with it.
func TestRefreshReplay_SecondReplayIsTheft(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	rig.rotate(t, t0)
	t2 := rig.replayOK(t, t0) // the one permitted replay

	_, err := rig.refresh(t0)
	if err == nil || !strings.Contains(err.Error(), "reuse detected") || !refused(err) {
		t.Fatalf("the second replay must be the theft response, got %v", err)
	}
	if rig.fam.marks != 1 {
		t.Errorf("MarkTheft called %d time(s), want exactly 1", rig.fam.marks)
	}
	if rec := rig.record(t, t2); !rec.Revoked {
		t.Error("the pair the replay issued outlived the theft response")
	}
	if _, err := rig.refresh(t2); err == nil {
		t.Error("the replay's pair still refreshes after the family was revoked")
	}
}

// The window is measured from the rotation, not from anything the client says.
func TestRefreshReplay_OutsideTheWindowIsTheft(t *testing.T) {
	rig := newGraceRig(t, time.Nanosecond)
	t0 := rig.seed(t, "t0")
	rig.rotate(t, t0)

	if resp, err := rig.refresh(t0); err == nil {
		t.Fatalf("a replay outside the window got a pair (%d chars of access token)", len(resp.AccessToken))
	}
	if rig.fam.marks != 1 {
		t.Errorf("MarkTheft called %d time(s), want 1", rig.fam.marks)
	}
}

// A token no rotation consumed never gets the grace: one revoked on logout,
// one swept with its family.
func TestRefreshReplay_TokensNoRotationConsumedGetNoGrace(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)

	// Revoked on logout (RFC 7009) before it was ever used: the theft response,
	// as in production, where the row is kept and marked.
	loggedOut := rig.seed(t, "logout")
	if err := rig.repo.RevokeRefreshToken(context.Background(), testTenantID, hashTokenSHA256(loggedOut)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if resp, err := rig.refresh(loggedOut); err == nil {
		t.Errorf("a token revoked on logout refreshed again (%d chars of access token)", len(resp.AccessToken))
	} else if !refused(err) || !strings.Contains(err.Error(), "reuse detected") {
		t.Errorf("a token revoked on logout: want the theft response, got %v", err)
	}

	// A live successor whose family was swept (revoked, never consumed).
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	family := rig.record(t, t1).FamilyID
	if err := rig.repo.RevokeRefreshTokensByFamily(context.Background(), testTenantID, family); err != nil {
		t.Fatalf("revoke family: %v", err)
	}
	if resp, err := rig.refresh(t1); err == nil {
		t.Errorf("a token swept with its family refreshed again (%d chars of access token)", len(resp.AccessToken))
	}
	if rec := rig.record(t, t1); rec.UsedAt != nil {
		t.Error("a family sweep wrote used_at on a token no rotation consumed")
	}
}

// Whatever revoked the successor after the rotation - here a sign-out of the
// user's sessions for the client - ends the grace: there is no lost answer to
// make good for a family that was switched off on purpose.
func TestRefreshReplay_AfterTheSuccessorWasRevokedIsTheft(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	lost := rig.record(t, t1)
	if err := rig.repo.RevokeRefreshTokensByUserClient(context.Background(), testTenantID, lost.UserID, lost.ClientID); err != nil {
		t.Fatalf("revoke user+client: %v", err)
	}

	if resp, err := rig.refresh(t0); err == nil {
		t.Fatalf("a replay after its successor was revoked got a pair (%d chars of access token)", len(resp.AccessToken))
	} else if !refused(err) {
		t.Errorf("want the theft response, got %v", err)
	}
	if rig.fam.marks != 1 {
		t.Errorf("MarkTheft called %d time(s), want 1", rig.fam.marks)
	}
}

// The client went on: it rotated the successor, so it did receive the
// rotation's answer. A replay of the spent token after that is theft, and it
// takes the chain the client is using.
func TestRefreshReplay_AfterTheClientWentOnIsTheft(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	t1b := rig.rotate(t, t1) // the client did get T1 and refreshed with it
	family := rig.record(t, t1b).FamilyID

	if resp, err := rig.refresh(t0); err == nil {
		t.Fatalf("a replay after the client went on got a pair (%d chars of access token)", len(resp.AccessToken))
	} else if !refused(err) {
		t.Errorf("want the theft response, got %v", err)
	}
	if !rig.fam.flagged(family) || rig.fam.marks != 1 {
		t.Errorf("the family is not flagged stolen (flagged=%v, marks=%d)", rig.fam.flagged(family), rig.fam.marks)
	}
	if !rig.record(t, t1b).Revoked {
		t.Error("the chain the client was using outlived the theft response")
	}
}

// A family already judged stolen gets no second chance.
func TestRefreshReplay_FamilyFlaggedStolenGetsNoGrace(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	rig.fam.record(rig.record(t, t1).FamilyID)["theft_detected"] = true

	if resp, err := rig.refresh(t0); err == nil {
		t.Errorf("a replay in a family flagged stolen got a pair (%d chars of access token)", len(resp.AccessToken))
	}
}

// The token still belongs to the client it was issued to: another client's
// replay is refused before the grace is even considered, and harms nobody.
func TestRefreshReplay_OnlyForTheClientTheTokenWasIssuedTo(t *testing.T) {
	rig := newGraceRig(t, 30*time.Second)
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	other := rig.addClient(t)

	if resp, err := rig.refreshAs(t0, other.ClientID); err == nil {
		t.Errorf("another client replayed the token and got a pair (%d chars of access token)", len(resp.AccessToken))
	} else if !strings.Contains(err.Error(), "different client") {
		t.Errorf("want the different-client refusal, got %v", err)
	}
	if rig.fam.marks != 0 {
		t.Errorf("another client's replay marked the family stolen (%d time(s))", rig.fam.marks)
	}
	rig.rotate(t, t1) // the rightful client is unaffected
}

// lateStoreRepo is the in-memory repository with one injected event: right
// after a family sweep it stores one more live token of that family - what a
// rotation of the successor looks like whose consume landed between the
// replay's claim and its sweep and whose token was stored after it.
type lateStoreRepo struct {
	*repository.MemoryIDTokenRepository
	late   *domain.RefreshTokenRecord
	stored int
}

func (r *lateStoreRepo) RevokeRefreshTokensByFamily(ctx context.Context, tenantID uuid.UUID, familyID string) error {
	if err := r.MemoryIDTokenRepository.RevokeRefreshTokensByFamily(ctx, tenantID, familyID); err != nil {
		return err
	}
	if r.late == nil {
		return nil
	}
	r.late.FamilyID = familyID
	late := r.late
	r.late = nil // injected once: the sweep that answers the theft finds nothing to add
	if err := r.StoreRefreshToken(ctx, late); err != nil {
		return err
	}
	r.stored++
	return nil
}

// A chain that split beside the replay: a rotation of the successor stored
// its token after the replay's sweep, so two live tokens sit in one family.
// The replay does not let that stand - it is answered as theft, and both
// chains are taken.
func TestRefreshReplay_AChainThatSplitBesideTheReplayIsTheft(t *testing.T) {
	lateHash := "hash-late-" + uuid.NewString()
	wrapped := &lateStoreRepo{
		MemoryIDTokenRepository: repository.NewMemoryIDTokenRepository(),
		late: &domain.RefreshTokenRecord{
			ID: uuid.New(), TenantID: testTenantID, TokenHash: lateHash, Scope: []string{"openid"},
			ExpiresAt: time.Now().Add(24 * time.Hour),
		},
	}
	rig := newGraceRigOver(t, 30*time.Second, wrapped, wrapped.MemoryIDTokenRepository)
	t0 := rig.seed(t, "t0")
	t1 := rig.rotate(t, t0)
	family := rig.record(t, t1).FamilyID

	resp, err := rig.refresh(t0)
	if err == nil {
		t.Fatalf("a replay beside a split chain got a pair (%d chars of access token)", len(resp.AccessToken))
	} else if !refused(err) || !strings.Contains(err.Error(), "reuse detected") {
		t.Errorf("want the theft response, got %v", err)
	}
	if wrapped.stored != 1 {
		t.Fatalf("the late token was injected %d time(s), want exactly 1", wrapped.stored)
	}
	if rec, _ := wrapped.GetRefreshToken(context.Background(), testTenantID, lateHash); rec == nil || !rec.Revoked {
		t.Error("the chain that split off outlived the theft response")
	}
	if !rig.fam.flagged(family) {
		t.Error("the family is not flagged stolen after a split chain")
	}
	if n, _ := wrapped.CountLiveRefreshTokensByFamily(context.Background(), testTenantID, family); n != 0 {
		t.Errorf("the family still holds %d live token(s), want 0", n)
	}
}

// A second replay of a spent ROOT token is theft, and the response reaches the
// root's family: the record carries none, its chain is the family it roots at
// its own ID. It takes the pair the first replay issued, flags the family (so
// a presentation racing the first replay is caught by the grant's guard), and
// leaves the user's other chains alone - the narrowest reach, as for every
// other token.
func TestRefreshReplay_SecondReplayOfARootTokenFlagsItsFamily(t *testing.T) {
	user := uuid.New()
	rig := newGraceRig(t, 30*time.Second)
	a0 := rig.seedFor(t, "a0", "", user) // no family on its row: written before families were tracked
	rig.rotate(t, a0)
	t2 := rig.replayOK(t, a0)
	root := rig.record(t, a0).ID.String()
	b0 := rig.seedFor(t, "b0", "fam-"+uuid.NewString(), user) // the same user's other chain

	if _, err := rig.refresh(a0); err == nil || !refused(err) {
		t.Fatalf("the second replay of a spent root must be the theft response, got %v", err)
	}
	if !rig.fam.flagged(root) {
		t.Error("the root's family is not flagged stolen")
	}
	if rec := rig.record(t, t2); !rec.Revoked {
		t.Error("the pair the first replay issued outlived the theft response")
	}
	if rec := rig.record(t, b0); rec.Revoked {
		t.Error("the theft response reached another chain of the same user")
	}
	rig.rotate(t, b0)
}

// racingConsumeRepo is the in-memory repository with one injected event: the
// consume the grant performs at step 7 is lost to another request - the token
// is consumed for real and that request stores its successor - and false is
// reported to the grant.
type racingConsumeRepo struct {
	*repository.MemoryIDTokenRepository
	lost int
}

func (r *racingConsumeRepo) ConsumeRefreshToken(ctx context.Context, tenantID uuid.UUID, tokenHash string) (bool, error) {
	rec, err := r.MemoryIDTokenRepository.GetRefreshToken(ctx, tenantID, tokenHash)
	if err != nil || rec == nil {
		return false, err
	}
	won, err := r.MemoryIDTokenRepository.ConsumeRefreshToken(ctx, tenantID, tokenHash)
	if err != nil || !won {
		return won, err
	}
	family := rec.FamilyID
	if family == "" && rec.ID != uuid.Nil {
		family = rec.ID.String()
	}
	if err := r.StoreRefreshToken(ctx, &domain.RefreshTokenRecord{
		ID: uuid.New(), TenantID: tenantID, ClientID: rec.ClientID, UserID: rec.UserID,
		TokenHash: "hash-winner-" + uuid.NewString(), Scope: rec.Scope, FamilyID: family,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}); err != nil {
		return false, err
	}
	r.lost++
	return false, nil
}

// Two refreshes of one row without a family race each other. The loser's
// theft response reaches the family the winner's rotation roots at the row's
// ID - it is flagged, the winner's successor is taken - and the user's other
// chains are left alone, as for a row that carries its family.
func TestRefreshToken_LoserOfARacingConsumeFlagsTheFamilyOfAFamilylessRow(t *testing.T) {
	user := uuid.New()
	wrapped := &racingConsumeRepo{MemoryIDTokenRepository: repository.NewMemoryIDTokenRepository()}
	rig := newGraceRigOver(t, 30*time.Second, wrapped, wrapped.MemoryIDTokenRepository)
	t0 := rig.seedFor(t, "t0", "", user)
	b0 := rig.seedFor(t, "b0", "fam-"+uuid.NewString(), user) // the same user's other chain
	root := rig.record(t, t0).ID.String()

	if _, err := rig.refresh(t0); err == nil || !refused(err) {
		t.Fatalf("the loser of a racing consume must get the theft response, got %v", err)
	}
	if wrapped.lost != 1 {
		t.Fatalf("the consume was lost %d time(s), want exactly 1", wrapped.lost)
	}
	if !rig.fam.flagged(root) {
		t.Error("the family the winner's rotation roots at the row's ID is not flagged stolen")
	}
	if n, _ := wrapped.CountLiveRefreshTokensByFamily(context.Background(), testTenantID, root); n != 0 {
		t.Errorf("the winner's chain holds %d live token(s), want 0", n)
	}
	if rec := rig.record(t, b0); rec.Revoked {
		t.Error("the theft response reached another chain of the same user")
	}
}

// Zero keeps every replay the theft response it was.
func TestRefreshReplay_OffByDefault(t *testing.T) {
	rig := newGraceRig(t, 0)
	t0 := rig.seed(t, "t0")
	rig.rotate(t, t0)

	if resp, err := rig.refresh(t0); err == nil {
		t.Errorf("with the grace off a replay got a pair (%d chars of access token)", len(resp.AccessToken))
	}
	if rig.fam.marks != 1 {
		t.Errorf("MarkTheft called %d time(s), want 1", rig.fam.marks)
	}
}
