package service

import (
	"testing"
	"time"

	ggidauth "github.com/ggid/ggid/pkg/auth"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
)

// refreshRepoOf returns the in-memory refresh-token mock wired into env.
func refreshRepoOf(env *taTestEnv) *taRefreshRepo {
	return env.svc.tokenService.refreshRepo.(*taRefreshRepo)
}

// seedSessionWithRefresh inserts a session (with JTI) plus two refresh tokens
// belonging to it, and returns the session.
func seedSessionWithRefresh(env *taTestEnv, tenantID, userID uuid.UUID, jti string) *domain.Session {
	sess := &domain.Session{
		ID:        uuid.New(),
		TenantID:  tenantID,
		UserID:    userID,
		JTI:       jti,
		TokenExp:  time.Now().Add(time.Hour),
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	env.sessRepo.sessions[sess.ID] = sess

	rr := refreshRepoOf(env)
	for i := 0; i < 2; i++ {
		tok := &domain.RefreshToken{ID: uuid.New(), SessionID: sess.ID, UserID: userID, TenantID: tenantID}
		rr.tokens[tok.ID.String()] = tok
	}
	return sess
}

// TestLogoutByJTI_RevokesSessionFamilyAndBlocklists is the R71 happy path: a
// caller presenting its own access token logs out -> its session is revoked,
// every refresh token of that session dies, and the jti is blocklisted.
func TestLogoutByJTI_RevokesSessionFamilyAndBlocklists(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	userID := uuid.New()
	jti := "jti-happy-1"
	sess := seedSessionWithRefresh(env, env.tenantID, userID, jti)

	if err := env.svc.LogoutByJTI(env.ctx(), jti, userID, env.tenantID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("LogoutByJTI: %v", err)
	}
	if sess.RevokedAt == nil {
		t.Fatalf("session not revoked")
	}
	for _, rt := range refreshRepoOf(env).tokens {
		if rt.SessionID == sess.ID && rt.RevokedAt == nil {
			t.Fatalf("refresh token %s of session survived logout", rt.ID)
		}
	}
	if !bl.IsRevoked(env.ctx(), jti) {
		t.Fatalf("jti not blocklisted after logout")
	}
}

// TestLogoutByJTI_CrossSubjectDoesNotRevoke: a (validly signed) token whose
// claims name subject A but whose jti resolves to a session of subject B must
// NOT revoke B's session or refresh tokens. The presenter's jti is still
// blocklisted (fail-closed against the presenter only).
func TestLogoutByJTI_CrossSubjectDoesNotRevoke(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	victim := uuid.New()
	attacker := uuid.New()
	jti := "jti-cross-1"
	sess := seedSessionWithRefresh(env, env.tenantID, victim, jti)

	// attacker presents claims for themselves but the victim's jti
	if err := env.svc.LogoutByJTI(env.ctx(), jti, attacker, env.tenantID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("LogoutByJTI: %v", err)
	}
	if sess.RevokedAt != nil {
		t.Fatalf("cross-subject logout revoked the victim's session")
	}
	for _, rt := range refreshRepoOf(env).tokens {
		if rt.RevokedAt != nil {
			t.Fatalf("cross-subject logout revoked a refresh token (%s)", rt.ID)
		}
	}
	if !bl.IsRevoked(env.ctx(), jti) {
		t.Fatalf("presented jti should still be blocklisted")
	}
}

// TestLogoutByJTI_UnknownJTIBlocklists: degraded-tracking path (#957) - no
// session row carries the jti. Must not error, and the jti is still blocklisted
// so the access token dies at the gateway.
func TestLogoutByJTI_UnknownJTIBlocklists(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	jti := "jti-unknown-1"
	if err := env.svc.LogoutByJTI(env.ctx(), jti, uuid.New(), env.tenantID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("LogoutByJTI(unknown jti): %v", err)
	}
	if !bl.IsRevoked(env.ctx(), jti) {
		t.Fatalf("unknown-jti logout did not blocklist the presented jti")
	}
}

// TestLogoutByJTI_ExpiredTokenUsesFallbackTTL: an already-expired access token
// must still land on the blocklist (fallback TTL) rather than be skipped.
func TestLogoutByJTI_ExpiredTokenUsesFallbackTTL(t *testing.T) {
	env := newTaTestEnv(t)
	bl := ggidauth.NewJTIBlocklist(env.rdb)
	env.svc.SetJTIBlocklist(bl)

	jti := "jti-expired-1"
	if err := env.svc.LogoutByJTI(env.ctx(), jti, uuid.New(), env.tenantID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("LogoutByJTI(expired): %v", err)
	}
	if !bl.IsRevoked(env.ctx(), jti) {
		t.Fatalf("expired token jti not blocklisted")
	}
}

func TestLogoutByJTI_EmptyJTIRejected(t *testing.T) {
	env := newTaTestEnv(t)
	if err := env.svc.LogoutByJTI(env.ctx(), "  ", uuid.New(), env.tenantID, time.Now()); err == nil {
		t.Fatalf("empty jti must be rejected")
	}
}
