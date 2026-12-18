package server

// Token-tamper regression for the Bearer leg of POST /api/v1/auth/logout
// (R71). The handler trusts identity claims (sub / tenant_id / jti) read
// from the presented access token, so every signature-bypass shape must be
// rejected BEFORE LogoutByJTI runs:
//
//   - flipped byte in the signature            -> 401
//   - alg:none (unsigned) with the same claims -> 401
//   - token signed by a key the server does not hold -> 401
//   - no Authorization header and no refresh_token -> 401
//
// The pass leg proves the verifier is not simply rejecting everything: a
// properly signed token reaches LogoutByJTI and revokes the owning session.
// These mirror the black-box tamper probes run against auth.ggid.dev
// (docs/pentest-ggid-2026-12-01.md, sweep-2 token section).

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// jtiKeyProvider is the smallest KeyProvider: an in-memory RSA key.
type jtiKeyProvider struct{ priv *rsa.PrivateKey }

func (p *jtiKeyProvider) Metadata() ggidcrypto.KeyMetadata {
	return ggidcrypto.KeyMetadata{KeyID: "jti-test-key", Algorithm: ggidcrypto.RS256, Use: "sig"}
}
func (p *jtiKeyProvider) Public() crypto.PublicKey { return &p.priv.PublicKey }
func (p *jtiKeyProvider) Signer() crypto.Signer    { return p.priv }
func (p *jtiKeyProvider) Close() error             { return nil }

// jtiSessionRepo fakes only what LogoutByJTI touches. Every other method of
// the embedded interface panics if reached, which keeps the test honest
// about the code path exercised.
type jtiSessionRepo struct {
	service.SessionRepo
	sess    *domain.Session
	revoked bool
}

func (f *jtiSessionRepo) FindByJTI(_ context.Context, jti string) (*domain.Session, error) {
	if f.sess == nil || f.sess.JTI != jti {
		return nil, domain.ErrSessionNotFound
	}
	return f.sess, nil
}
func (f *jtiSessionRepo) Revoke(_ context.Context, id uuid.UUID) error {
	f.revoked = id == f.sess.ID
	return nil
}

type jtiRefreshRepo struct {
	service.RefreshTokenRepo
	revokedSessions []uuid.UUID
}

func (f *jtiRefreshRepo) RevokeAllForSession(_ context.Context, sessionID uuid.UUID) error {
	f.revokedSessions = append(f.revokedSessions, sessionID)
	return nil
}

func jtiRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	return k
}

func jtiHandler(t *testing.T, kp *jtiKeyProvider, sRepo *jtiSessionRepo, rRepo *jtiRefreshRepo) *Handler {
	t.Helper()
	tokenSvc, err := service.NewTokenService(kp, "ggid-auth", "ggid", time.Hour, rRepo, nil)
	if err != nil {
		t.Fatalf("token service: %v", err)
	}
	svc := service.NewAuthService(&conf.Config{}, nil, nil, tokenSvc,
		service.NewSessionService(sRepo), nil, service.NewRateLimiter(nil), nil, nil)
	return &Handler{authSvc: svc}
}

// jtiSign mints an access token with the given key (nil key -> alg:none,
// unsigned) carrying the claims the handler trusts.
func jtiSign(t *testing.T, priv *rsa.PrivateKey, sub, tenant, jti string) string {
	t.Helper()
	claims := jwt.MapClaims{
		"sub":       sub,
		"tenant_id": tenant,
		"jti":       jti,
		"iat":       time.Now().Add(-time.Minute).Unix(),
		"exp":       time.Now().Add(time.Hour).Unix(),
	}
	if priv == nil {
		hdr := `{"alg":"none","typ":"JWT"}`
		pl, _ := json.Marshal(claims)
		return base64.RawURLEncoding.EncodeToString([]byte(hdr)) + "." +
			base64.RawURLEncoding.EncodeToString(pl) + "."
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	s, err := tok.SignedString(priv)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return s
}

// jtiFlipSignature changes one base64url character in the MIDDLE of the
// signature segment without touching header or payload. A middle character
// always carries six significant bits, so the decoded signature is
// guaranteed to differ (the final character of a 256-byte signature only
// carries two significant bits, and flipping it can decode identically).
func jtiFlipSignature(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || len(parts[2]) < 4 {
		return tok
	}
	sig := []byte(parts[2])
	i := len(sig) / 2
	if sig[i] == 'A' {
		sig[i] = 'B'
	} else {
		sig[i] = 'A'
	}
	parts[2] = string(sig)
	return strings.Join(parts, ".")
}

func jtiLogoutReq(tok string, withRefresh bool) *http.Request {
	body := ""
	if withRefresh {
		body = `{"refresh_token":"whatever"}`
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req
}

func jtiCtx(t *testing.T) (string, string, *domain.Session) {
	t.Helper()
	uid, tid := uuid.New(), uuid.New()
	jti := uuid.NewString()
	sess := &domain.Session{ID: uuid.New(), TenantID: tid, UserID: uid, JTI: jti}
	return uid.String(), tid.String(), sess
}

func TestLogoutBearer_TamperedSignatureRejected(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	sRepo := &jtiSessionRepo{}
	rRepo := &jtiRefreshRepo{}
	h := jtiHandler(t, kp, sRepo, rRepo)

	sub, tenant, sess := jtiCtx(t)
	sRepo.sess = sess

	w := httptest.NewRecorder()
	h.logout(w, jtiLogoutReq(jtiFlipSignature(jtiSign(t, kp.priv, sub, tenant, sess.JTI)), false))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("flipped signature must 401, got %d body=%s", w.Code, w.Body.String())
	}
	if sRepo.revoked || len(rRepo.revokedSessions) > 0 {
		t.Fatalf("tampered token must not revoke anything (session=%v refresh=%d)", sRepo.revoked, len(rRepo.revokedSessions))
	}
}

func TestLogoutBearer_AlgNoneRejected(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	sRepo := &jtiSessionRepo{}
	rRepo := &jtiRefreshRepo{}
	h := jtiHandler(t, kp, sRepo, rRepo)
	sub, tenant, sess := jtiCtx(t)
	sRepo.sess = sess

	w := httptest.NewRecorder()
	h.logout(w, jtiLogoutReq(jtiSign(t, nil, sub, tenant, sess.JTI), false))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("alg:none token must 401, got %d body=%s", w.Code, w.Body.String())
	}
	if sRepo.revoked || len(rRepo.revokedSessions) > 0 {
		t.Fatal("unsigned token must not revoke anything")
	}
}

func TestLogoutBearer_ForeignKeyRejected(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	sRepo := &jtiSessionRepo{}
	rRepo := &jtiRefreshRepo{}
	h := jtiHandler(t, kp, sRepo, rRepo)
	sub, tenant, sess := jtiCtx(t)
	sRepo.sess = sess

	w := httptest.NewRecorder()
	h.logout(w, jtiLogoutReq(jtiSign(t, jtiRSAKey(t), sub, tenant, sess.JTI), false))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("token signed by an unknown key must 401, got %d body=%s", w.Code, w.Body.String())
	}
	if sRepo.revoked || len(rRepo.revokedSessions) > 0 {
		t.Fatal("foreign-key token must not revoke anything")
	}
}

func TestLogoutBearer_NoCredentialsRejected(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	h := jtiHandler(t, kp, &jtiSessionRepo{}, &jtiRefreshRepo{})
	w := httptest.NewRecorder()
	h.logout(w, jtiLogoutReq("", false))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("logout without bearer or refresh token must 401, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestLogoutBearer_ValidTokenRevokesSession(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	sRepo := &jtiSessionRepo{}
	rRepo := &jtiRefreshRepo{}
	h := jtiHandler(t, kp, sRepo, rRepo)
	sub, tenant, sess := jtiCtx(t)
	sRepo.sess = sess

	w := httptest.NewRecorder()
	h.logout(w, jtiLogoutReq(jtiSign(t, kp.priv, sub, tenant, sess.JTI), false))
	if w.Code != http.StatusOK {
		t.Fatalf("valid token must log out, got %d body=%s", w.Code, w.Body.String())
	}
	if !sRepo.revoked || len(rRepo.revokedSessions) != 1 {
		t.Fatalf("valid token must revoke session and refresh family (session=%v refresh=%d)", sRepo.revoked, len(rRepo.revokedSessions))
	}
}
