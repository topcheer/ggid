package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/google/uuid"
)

// --- OIDC CIBA (Client-Initiated Backchannel Authentication) ---

// BackchannelAuthRequest holds parameters for the CIBA flow.
type BackchannelAuthRequest struct {
	TenantID        uuid.UUID
	ClientID        string
	ClientSecret    string
	Scope           string
	ACRValues       string
	LoginHint       string // hint: username, email, phone number
	LoginHintToken  string // hint: JWT or opaque token
	IDTokenHint     string // hint: existing ID token
	BindingMessage  string // user-friendly message to display on auth device
	UserCode        string // PIN the user must enter
	RequestedExpiry int    // requested lifetime of auth_req_id in seconds
	Context         string // opaque context for the consumption device
}

// BackchannelAuthResponse is returned from the CIBA backchannel authentication endpoint.
type BackchannelAuthResponse struct {
	AuthReqID string `json:"auth_req_id"` // identifier to poll the token endpoint
	ExpiresIn int    `json:"expires_in"`  // seconds until auth_req_id expires
	Interval  int    `json:"interval"`    // minimum polling interval in seconds
}

// CIBAStatus represents the status of a CIBA authentication request.
type CIBAStatus string

const (
	CIBAStatusPending  CIBAStatus = "pending"
	CIBAStatusApproved CIBAStatus = "approved"
	CIBAStatusDenied   CIBAStatus = "denied"
	CIBAStatusExpired  CIBAStatus = "expired"
)

// cibaEntry stores a CIBA authentication request.
type cibaEntry struct {
	ClientID       uuid.UUID
	ClientIDSrc    string // original gcid_xxx string for client matching
	TenantID       uuid.UUID
	UserID         uuid.UUID
	Status         CIBAStatus
	BindingMessage string
	Scope          string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	LastPoll       time.Time
}

const (
	cibaDefaultExpiry   = 300 // 5 minutes
	cibaDefaultInterval = 5   // 5 seconds minimum polling
)

var (
	cibaStore    sync.Map // authReqID -> cibaEntry (Redis-unavailable fallback)
	cibaClaims   sync.Map // authReqID -> struct{} (in-memory single-use claim fallback, #201)
	cibaLastPoll sync.Map // authReqID -> RFC3339 timestamp (in-memory slow_down fallback, #201)
)

// cibaStoreRedis stores a CIBA entry to Redis with TTL, falling back to in-memory.
func (s *OAuthService) cibaStoreRedis(ctx context.Context, authReqID string, entry cibaEntry, ttl time.Duration) {
	// (#201 R79) When Redis is present it is the system of record: do NOT
	// also shadow the entry in the local sync.Map - with >1 replica a local
	// copy goes permanently stale (approve on another instance is never
	// observed here). The map is only a Redis-unavailable fallback.
	if s.rdb != nil {
		if data, err := json.Marshal(entry); err == nil {
			if err := s.rdb.Set(ctx, "ciba:session:"+authReqID, data, ttl); err == nil {
				return
			}
		}
	}
	cibaStore.Store(authReqID, entry)
}

// cibaLoadRedis loads a CIBA entry: Redis first (system of record), local
// map only as fallback (#201 R79 - the map previously shadowed Redis).
func (s *OAuthService) cibaLoadRedis(ctx context.Context, authReqID string) (cibaEntry, bool) {
	if s.rdb != nil {
		if data, err := s.rdb.Get(ctx, "ciba:session:"+authReqID); err == nil && data != "" {
			var entry cibaEntry
			if json.Unmarshal([]byte(data), &entry) == nil {
				return entry, true
			}
		}
	}
	if val, ok := cibaStore.Load(authReqID); ok {
		return val.(cibaEntry), true
	}
	return cibaEntry{}, false
}

// cibaClaim atomically claims the right to consume an approved CIBA entry
// (#201 R79): exactly one concurrent poll wins and issues the token. SetNX
// on Redis when available (cross-replica), LoadOrStore locally otherwise.
func (s *OAuthService) cibaClaim(ctx context.Context, authReqID string, ttl time.Duration) bool {
	if ttl <= 0 {
		ttl = time.Minute
	}
	if s.rdb != nil {
		if ok, err := s.rdb.SetNX(ctx, "ciba:claimed:"+authReqID, "1", ttl); err == nil {
			return ok
		}
		// Redis error: fall through to the in-memory guard (best effort).
	}
	_, alreadyClaimed := cibaClaims.LoadOrStore(authReqID, struct{}{})
	return !alreadyClaimed
}

// cibaRecordPoll records the last-poll timestamp in a SEPARATE key so a
// poll never writes the shared entry back (#201 R79: the old full-object
// write-back of LastPoll could revert a concurrent Approve/Deny status
// change - lost update).
func (s *OAuthService) cibaRecordPoll(ctx context.Context, authReqID string, ttl time.Duration) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if ttl <= 0 {
		ttl = time.Minute
	}
	if s.rdb != nil {
		if err := s.rdb.Set(ctx, "ciba:lastpoll:"+authReqID, now, ttl); err == nil {
			return
		}
	}
	cibaLastPoll.Store(authReqID, now)
}

// cibaLastPollAt returns the recorded last-poll timestamp, if any.
func (s *OAuthService) cibaLastPollAt(ctx context.Context, authReqID string) (time.Time, bool) {
	var raw string
	if s.rdb != nil {
		if v, err := s.rdb.Get(ctx, "ciba:lastpoll:"+authReqID); err == nil && v != "" {
			raw = v
		}
	}
	if raw == "" {
		if v, ok := cibaLastPoll.Load(authReqID); ok {
			raw = v.(string)
		}
	}
	if raw == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

// cibaDeleteRedis removes a CIBA entry from both Redis and in-memory.
func (s *OAuthService) cibaDeleteRedis(ctx context.Context, authReqID string) {
	cibaStore.Delete(authReqID)
	if s.rdb != nil {
		s.rdb.Del(ctx, "ciba:session:"+authReqID)
	}
}

// BackchannelAuthentication implements the OIDC CIBA flow: accepts
// authentication parameters, returns auth_req_id for polling.
func (s *OAuthService) BackchannelAuthentication(ctx context.Context, req *BackchannelAuthRequest) (*BackchannelAuthResponse, error) {
	// 1. Validate client.
	client, err := s.clientRepo.GetClientByID(ctx, req.TenantID, req.ClientID)
	if err != nil {
		return nil, errors.Unauthenticated("client authentication failed")
	}

	// Verify secret for confidential clients.
	if client.IsConfidential() {
		ok, _ := verifyClientSecret(req.ClientSecret, client.ClientSecretHash)
		if !ok {
			return nil, errors.Unauthenticated("invalid client credentials")
		}
	}

	// 2. Check CIBA grant type support.
	// Accept both the OIDF standard URI and the IETF URI advertised in discovery.
	if !client.SupportsGrantType("urn:openid:params:grant-type:ciba") &&
		!client.SupportsGrantType("urn:ietf:params:oauth:grant-type:ciba") {
		return nil, errors.InvalidArgument("client does not support CIBA flow")
	}

	// 3. Require at least one user identification hint.
	if req.LoginHint == "" && req.LoginHintToken == "" && req.IDTokenHint == "" {
		return nil, errors.InvalidArgument("at least one of login_hint, login_hint_token, id_token_hint is required")
	}

	// 4. Determine expiry.
	expiry := cibaDefaultExpiry
	if req.RequestedExpiry > 0 && req.RequestedExpiry <= 900 {
		expiry = req.RequestedExpiry
	}

	// 5. Generate auth_req_id.
	authReqID := generateAuthReqID()

	// 6. Resolve user from hint (resolve userID from login_hint).
	var userID uuid.UUID
	if req.LoginHint != "" {
		// Try to parse as UUID, or derive a synthetic ID.
		if u, err := uuid.Parse(req.LoginHint); err == nil {
			userID = u
		} else {
			userID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("ciba:"+req.LoginHint))
		}
	} else {
		userID = uuid.New()
	}

	s.cibaStoreRedis(ctx, authReqID, cibaEntry{
		ClientID:       client.ID,
		ClientIDSrc:    req.ClientID,
		TenantID:       req.TenantID,
		UserID:         userID,
		Status:         CIBAStatusPending,
		BindingMessage: req.BindingMessage,
		Scope:          req.Scope,
		CreatedAt:      time.Now(),
		ExpiresAt:      time.Now().Add(time.Duration(expiry) * time.Second),
	}, time.Duration(expiry)*time.Second)

	return &BackchannelAuthResponse{
		AuthReqID: authReqID,
		ExpiresIn: expiry,
		Interval:  cibaDefaultInterval,
	}, nil
}

// PollCIBAToken polls for completion of a CIBA authentication request.
// Returns a token response if the user approved, or an error indicating
// pending, slow_down, or expired.
func (s *OAuthService) PollCIBAToken(ctx context.Context, tenantID uuid.UUID, authReqID, clientID, clientSecret string) (*TokenResponse, error) {
	entry, ok := s.cibaLoadRedis(ctx, authReqID)
	if !ok {
		return nil, &CIBAError{Err: "invalid_grant", Desc: "unknown or expired auth_req_id"}
	}

	// SECURITY (RFC 9126 §7): Only the originating client may poll for the token.
	if clientID != entry.ClientID.String() && clientID != entry.ClientIDSrc {
		return nil, &CIBAError{Err: "invalid_grant", Desc: "auth_req_id was not issued to this client"}
	}
	// SECURITY (RFC 9126 §7): Authenticate the client.
	// - Confidential clients MUST present a valid secret.
	// - Public clients rely on the auth_req_id binding (already verified above).
	// Previously, empty clientSecret bypassed auth entirely, allowing
	// confidential clients to poll without credentials.
	client, _ := s.GetClientForAuth(ctx, clientID)
	if client != nil && client.Type == domain.ClientTypeConfidential {
		if clientSecret == "" {
			return nil, &CIBAError{Err: "invalid_client", Desc: "client authentication required"}
		}
		if err := s.AuthenticateClient(ctx, clientID, clientSecret); err != nil {
			return nil, &CIBAError{Err: "invalid_client", Desc: "client authentication failed"}
		}
	} else if clientSecret != "" {
		// Public client provided a secret — verify it anyway for defense-in-depth
		if err := s.AuthenticateClient(ctx, clientID, clientSecret); err != nil {
			return nil, &CIBAError{Err: "invalid_client", Desc: "client authentication failed"}
		}
	}
	if tenantID != entry.TenantID {
		return nil, &CIBAError{Err: "invalid_grant", Desc: "tenant mismatch"}
	}

	// Check expiry.
	if time.Now().After(entry.ExpiresAt) {
		s.cibaDeleteRedis(ctx, authReqID)
		return nil, &CIBAError{Err: "expired_token", Desc: "auth_req_id has expired"}
	}

	// Check polling interval (slow_down). LastPoll lives in a separate key
	// (#201 R79) - polls never write the shared entry back.
	lastPollTTL := time.Until(entry.ExpiresAt)
	if ts, ok := s.cibaLastPollAt(ctx, authReqID); ok && time.Since(ts) < time.Duration(cibaDefaultInterval)*time.Second {
		return nil, &CIBAError{Err: "slow_down", Desc: "polling too fast"}
	}
	s.cibaRecordPoll(ctx, authReqID, lastPollTTL)

	// Check status.
	switch entry.Status {
	case CIBAStatusPending:
		return nil, &CIBAError{Err: "authorization_pending", Desc: "user has not yet responded"}

	case CIBAStatusApproved:
		// SECURITY (#201 R79): claim-before-issue. The old Get-then-Del let
		// two concurrent polls both see approved and both issue tokens.
		// Exactly one poll wins the claim; the loser answers pending.
		if !s.cibaClaim(ctx, authReqID, lastPollTTL) {
			return nil, &CIBAError{Err: "authorization_pending", Desc: "authorization request is being consumed"}
		}
		s.cibaDeleteRedis(ctx, authReqID)
		// Issue access token for the resolved user.
		scopes := strings.Fields(entry.Scope)
		accessToken, expiresIn, err := s.issueAccessToken(ctx, entry.UserID, entry.TenantID, clientID, entry.Scope)
		if err != nil {
			return nil, errors.Internal("issue CIBA access token", err)
		}
		return &TokenResponse{
			AccessToken: accessToken,
			TokenType:   "Bearer",
			ExpiresIn:   expiresIn,
			Scope:       joinScopes(scopes),
		}, nil

	case CIBAStatusDenied:
		s.cibaDeleteRedis(ctx, authReqID)
		return nil, &CIBAError{Err: "access_denied", Desc: "user denied the authentication request"}

	default:
		return nil, &CIBAError{Err: "invalid_grant", Desc: "unexpected CIBA status"}
	}
}

// ApproveCIBAAuth marks a CIBA authentication request as approved.
// This is called by the authentication device (e.g., mobile app) after user consent.
func (s *OAuthService) ApproveCIBAAuth(authReqID string) error {
	ctx := context.Background()
	entry, ok := s.cibaLoadRedis(ctx, authReqID)
	if !ok {
		return fmt.Errorf("auth_req_id not found")
	}
	if time.Now().After(entry.ExpiresAt) {
		s.cibaDeleteRedis(ctx, authReqID)
		return fmt.Errorf("auth_req_id expired")
	}
	entry.Status = CIBAStatusApproved
	s.cibaStoreRedis(ctx, authReqID, entry, time.Until(entry.ExpiresAt))
	return nil
}

// DenyCIBAAuth marks a CIBA authentication request as denied.
func (s *OAuthService) DenyCIBAAuth(authReqID string) error {
	ctx := context.Background()
	entry, ok := s.cibaLoadRedis(ctx, authReqID)
	if !ok {
		return fmt.Errorf("auth_req_id not found")
	}
	entry.Status = CIBAStatusDenied
	s.cibaStoreRedis(ctx, authReqID, entry, time.Until(entry.ExpiresAt))
	return nil
}

// CIBAError implements the OAuth2 error response for CIBA polling.
type CIBAError struct {
	Err  string `json:"error"`
	Desc string `json:"error_description"`
}

func (e *CIBAError) Error() string {
	return fmt.Sprintf("%s: %s", e.Err, e.Desc)
}

func generateAuthReqID() string {
	return uuid.New().String() + "-" + generateRandomString(32)
}

func generateRandomString(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = charsetForToken[cryptoRandInt(len(charsetForToken))]
	}
	return string(b)
}

var charsetForToken = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
