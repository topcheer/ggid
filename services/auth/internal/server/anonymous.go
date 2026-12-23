package server

// POST /api/v1/auth/anonymous - an anonymous device session (R279).
//
// A native app on a fresh device starts a session before anyone has signed
// in: it presents a stable device_id and the public OAuth client it is, and
// gets a user of the tenant that belongs to the device - email '', no
// password, is_anonymous, anonymous_device_id = the device - and a token
// set for it. The row is found again by (tenant, device_id) on every later
// call, so the same device always gets the same sub.
//
// The tokens are the OAuth service's to issue: this endpoint mints a one-time
// auth_ticket for the user and redeems it at the token endpoint with the
// auth-ticket grant, server to server, with the client's own client_id. The
// ticket carries openid, profile and offline_access, so the client gets a
// refresh token and keeps the session the way any other would.
//
// What the anonymous user may do later (adopting it into a signed-in account,
// deleting it) is R279 part B.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ggid/ggid/pkg/audit"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/service"
)

const (
	// anonymousDeviceIDMinLen / anonymousDeviceIDMaxLen bound the device_id.
	anonymousDeviceIDMinLen = 8
	anonymousDeviceIDMaxLen = 128

	// anonymousTicketGrant is the token-endpoint grant the ticket is redeemed
	// with (services/oauth/internal/service.AuthTicketGrantType).
	anonymousTicketGrant = "urn:ggid:grant-type:auth-ticket"

	// anonymousDefaultOAuthURL is where the OAuth service answers in the
	// compose network; OAUTH_SERVICE_URL overrides it.
	anonymousDefaultOAuthURL = "http://oauth:9005"

	anonymousDisplayName = "Anonymous device"
)

// anonymousScopes is what the ticket asks for: who the user is, its
// profile, and a refresh token so the session survives the access token.
var anonymousScopes = []string{"openid", "profile", "offline_access"}

// anonymousRequest is the body of POST /api/v1/auth/anonymous.
type anonymousRequest struct {
	DeviceID string `json:"device_id"`
	Platform string `json:"platform"`
	ClientID string `json:"client_id"`
}

// anonymousResponse is what POST /api/v1/auth/anonymous answers with.
type anonymousResponse struct {
	Sub          string `json:"sub"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

// anonymousTokenSet is the token endpoint's answer to the auth-ticket grant.
type anonymousTokenSet struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

// anonymousStore is what the endpoint needs from the database: whether the
// client_id names an enabled public client of the tenant, and the
// find-or-create of the anonymous user of a device. Production is the
// pool-backed implementation below; tests substitute a fake.
type anonymousStore interface {
	PublicClientExists(ctx context.Context, tenantID uuid.UUID, clientID string) (bool, error)
	FindOrCreateAnonymousUser(ctx context.Context, tenantID uuid.UUID, deviceID string) (userID uuid.UUID, created bool, err error)
}

// ticketRedeemer exchanges an auth_ticket at the OAuth token endpoint with
// the auth-ticket grant. Production is the HTTP call below; tests substitute.
type ticketRedeemer func(ctx context.Context, tenantID uuid.UUID, clientID, ticket string) (*anonymousTokenSet, error)

func (h *Handler) anonymousSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req anonymousRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	req.Platform = strings.ToLower(strings.TrimSpace(req.Platform))
	req.ClientID = strings.TrimSpace(req.ClientID)

	if !validAnonymousDeviceID(req.DeviceID) {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("device_id must be %d-%d printable ASCII characters without spaces", anonymousDeviceIDMinLen, anonymousDeviceIDMaxLen))
		return
	}
	switch req.Platform {
	case "ios", "macos", "android":
	default:
		writeError(w, http.StatusBadRequest, "platform must be one of ios, macos, android")
		return
	}

	// The tenant, the way /api/v1/auth/verify gets it: the context the
	// middleware filled from X-Tenant-ID, else the header itself.
	tenantID, ok := anonymousTenant(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "tenant context required: set X-Tenant-ID header")
		return
	}
	r = r.WithContext(ggidtenant.WithContext(r.Context(), &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	}))
	ctx := r.Context()
	ip := clientIP(r)

	// Per device and per source address, before any database or ticket work.
	if err := h.authSvc.CheckAnonymousSessionLimit(ctx, tenantID, req.DeviceID, ip); err != nil {
		if stderrors.Is(err, service.ErrRateLimitUnavailable) {
			slog.Error("anonymous session: the limiter could not be read", "error", err)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":       "service temporarily unavailable",
				"code":        "temporarily_unavailable",
				"retry_after": 5,
			})
			return
		}
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":       "too many anonymous session requests",
			"code":        "rate_limited",
			"retry_after": 60,
		})
		return
	}

	store := h.anonymousStoreOf()
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}

	// The client must be a public client of the tenant: the device holds no
	// secret, and the auth-ticket grant refuses every other kind anyway. An
	// unknown, disabled or confidential client answers the way the social
	// flow answers an app it does not know - 404 - and says nothing about
	// which of the three it was.
	known, err := store.PublicClientExists(ctx, tenantID, req.ClientID)
	if err != nil {
		slog.Error("anonymous session: look up the client", "tenant_id", tenantID, "client_id", req.ClientID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !known {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "client not found"})
		return
	}

	userID, created, err := store.FindOrCreateAnonymousUser(ctx, tenantID, req.DeviceID)
	if err != nil {
		slog.Error("anonymous session: find or create the user", "tenant_id", tenantID, "device_id", req.DeviceID, "error", err)
		writeInternalError(w, "anonymous session", err)
		return
	}

	// The ticket is the whole proof the OAuth service needs: one-time, 60s,
	// bound to this user and tenant.
	ticket, err := h.issueAuthTicket(ctx, tenantID, userID, anonymousScopes)
	if err != nil {
		slog.Error("anonymous session: issue auth ticket", "tenant_id", tenantID, "user_id", userID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "failed to issue auth ticket")
		return
	}

	redeem := h.ticketRedeemer
	if redeem == nil {
		redeem = h.redeemTicketAtOAuth
	}
	tokens, err := redeem(ctx, tenantID, req.ClientID, ticket)
	if err != nil {
		slog.Error("anonymous session: redeem auth ticket", "tenant_id", tenantID, "user_id", userID, "client_id", req.ClientID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "token issuance failed")
		return
	}
	if tokens.TokenType == "" {
		tokens.TokenType = "Bearer"
	}

	h.publishAnonymousEvents(tenantID, userID, created, req, ip, r.UserAgent())

	writeJSON(w, http.StatusOK, anonymousResponse{
		Sub:          userID.String(),
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		IDToken:      tokens.IDToken,
		TokenType:    tokens.TokenType,
		ExpiresIn:    tokens.ExpiresIn,
		Scope:        tokens.Scope,
	})
}

// validAnonymousDeviceID: 8-128 bytes, each a printable ASCII character
// (no spaces, no control characters, no multi-byte), so the value can be a
// Redis key and a URL form field unchanged.
func validAnonymousDeviceID(id string) bool {
	if len(id) < anonymousDeviceIDMinLen || len(id) > anonymousDeviceIDMaxLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x21 || id[i] > 0x7E {
			return false
		}
	}
	return true
}

// anonymousTenant is the tenant of the request: the context the middleware
// filled, else the X-Tenant-ID header parsed as a UUID.
func anonymousTenant(r *http.Request) (uuid.UUID, bool) {
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil && tc.TenantID != uuid.Nil {
		return tc.TenantID, true
	}
	id, err := uuid.Parse(strings.TrimSpace(r.Header.Get("X-Tenant-ID")))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

// anonymousStoreOf is the test seam, else the pool-backed store; nil when
// there is no database (the endpoint answers 503).
func (h *Handler) anonymousStoreOf() anonymousStore {
	if h.anonymousStore != nil {
		return h.anonymousStore
	}
	if h.pool == nil {
		return nil
	}
	return poolAnonymousStore{h: h}
}

// publishAnonymousEvents records the session in the audit trail:
// anonymous.created only for the call that made the row, anonymous.token_issued
// for every call that answered with tokens.
func (h *Handler) publishAnonymousEvents(tenantID, userID uuid.UUID, created bool, req anonymousRequest, ip, userAgent string) {
	var pub interface{ PublishAsync(audit.Event) }
	if h.anonymousAuditSink != nil {
		pub = h.anonymousAuditSink
	} else if h.auditPublisher != nil {
		pub = h.auditPublisher
	}
	if pub == nil {
		return
	}
	metadata := map[string]any{
		"device_id": req.DeviceID,
		"platform":  req.Platform,
		"client_id": req.ClientID,
	}
	if created {
		ev := audit.NewEvent("anonymous.created", "success", tenantID, userID)
		ev.ResourceType = "auth"
		ev.IPAddress = ip
		ev.UserAgent = userAgent
		ev.Metadata = metadata
		pub.PublishAsync(ev)
	}
	ev := audit.NewEvent("anonymous.token_issued", "success", tenantID, userID)
	ev.ResourceType = "auth"
	ev.IPAddress = ip
	ev.UserAgent = userAgent
	ev.Metadata = metadata
	pub.PublishAsync(ev)
}

// redeemTicketAtOAuth is the production redeemer: the auth-ticket grant at
// the OAuth service's token endpoint, with the tenant header and no secret.
func (h *Handler) redeemTicketAtOAuth(ctx context.Context, tenantID uuid.UUID, clientID, ticket string) (*anonymousTokenSet, error) {
	base := strings.TrimSpace(os.Getenv("OAUTH_SERVICE_URL"))
	if base == "" {
		base = anonymousDefaultOAuthURL
	}
	form := url.Values{}
	form.Set("grant_type", anonymousTicketGrant)
	form.Set("ticket", ticket)
	form.Set("client_id", clientID)

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(base, "/")+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Tenant-ID", tenantID.String())
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call the token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("read the token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The OAuth error body (RFC 6749 §5.2) is logged for the operator;
		// the device gets a plain failure.
		return nil, fmt.Errorf("token endpoint answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out anonymousTokenSet
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode the token response: %w", err)
	}
	if out.AccessToken == "" {
		return nil, fmt.Errorf("token endpoint answered without an access_token")
	}
	return &out, nil
}

// poolAnonymousStore is the database-backed anonymousStore: both statements
// run in a transaction that names the tenant (users and oauth_clients are
// under forced row-level security).
type poolAnonymousStore struct {
	h *Handler
}

// PublicClientExists: an enabled public client of the tenant.
func (s poolAnonymousStore) PublicClientExists(ctx context.Context, tenantID uuid.UUID, clientID string) (bool, error) {
	if clientID == "" {
		return false, nil
	}
	tx, err := s.h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var exists bool
	err = tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM oauth_clients
		  WHERE tenant_id = $1 AND client_id = $2 AND type = 'public' AND COALESCE(enabled, TRUE))`,
		tenantID, clientID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("look up the oauth client: %w", err)
	}
	return exists, nil
}

// FindOrCreateAnonymousUser returns the anonymous user of the device,
// creating it on the first call. Two first calls for one device race on
// users_tenant_anonymous_device_uk: the loser of the race re-reads the
// winner's row and returns that, created=false.
func (s poolAnonymousStore) FindOrCreateAnonymousUser(ctx context.Context, tenantID uuid.UUID, deviceID string) (uuid.UUID, bool, error) {
	if id, found, err := s.findAnonymousUser(ctx, tenantID, deviceID); err != nil || found {
		return id, false, err
	}

	userID := uuid.New()
	tx, err := s.h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer tx.Rollback(ctx)
	// The row the social JIT makes, without the person: no email (the
	// partial unique index on email leaves '' free for every anonymous user
	// of the tenant), no password, active, email not verified.
	_, err = tx.Exec(ctx,
		`INSERT INTO users (id, tenant_id, username, email, status, email_verified, display_name, is_anonymous, anonymous_device_id)
		 VALUES ($1, $2, $3, '', 'active', FALSE, $4, TRUE, $5)`,
		userID, tenantID, anonymousUsername(), anonymousDisplayName, deviceID)
	if err != nil {
		var pgErr *pgconn.PgError
		if stderrors.As(err, &pgErr) && pgErr.Code == "23505" {
			if id, found, rerr := s.findAnonymousUser(ctx, tenantID, deviceID); rerr == nil && found {
				return id, false, nil
			}
			return uuid.Nil, false, fmt.Errorf("create anonymous user: unique constraint, and no row to re-read")
		}
		return uuid.Nil, false, fmt.Errorf("create anonymous user: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, false, fmt.Errorf("commit anonymous user: %w", err)
	}
	return userID, true, nil
}

// findAnonymousUser is the live anonymous user of the device, if any.
func (s poolAnonymousStore) findAnonymousUser(ctx context.Context, tenantID uuid.UUID, deviceID string) (uuid.UUID, bool, error) {
	tx, err := s.h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer tx.Rollback(ctx)
	var idText string
	err = tx.QueryRow(ctx,
		`SELECT id::text FROM users
		 WHERE tenant_id = $1 AND anonymous_device_id = $2 AND is_anonymous AND deleted_at IS NULL`,
		tenantID, deviceID).Scan(&idText)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("look up the anonymous user: %w", err)
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("anonymous user id %q: %w", idText, err)
	}
	return id, true, nil
}

// anonymousUsername is anon_<16 hex>: within the username policy (3-64
// characters, no '@', whitespace or control characters), and not a name a
// person would type.
func anonymousUsername() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is a broken process; the error surfaces as a
		// duplicate username at worst.
		return "anon_" + hex.EncodeToString([]byte(uuid.NewString()))[:16]
	}
	return "anon_" + hex.EncodeToString(b[:])
}

// compile-time: the pool store is the production anonymousStore.
var _ anonymousStore = poolAnonymousStore{}
