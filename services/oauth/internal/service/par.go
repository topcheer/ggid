package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/errors"
	"github.com/google/uuid"
)

// --- RFC 9126: Pushed Authorization Requests (PAR) ---

// PushedAuthorizationRequest holds the parameters for PAR.
type PushedAuthorizationRequest struct {
	TenantID            uuid.UUID
	ClientID            string
	ClientSecret        string
	RedirectURI         string
	ResponseType        string
	Scope               string
	State               string
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	UserID              uuid.UUID
}

// PushedAuthorizationResponse is returned from the PAR endpoint.
type PushedAuthorizationResponse struct {
	RequestURI string `json:"request_uri"` // urn:ietf:params:oauth:request_uri:<uuid>
	ExpiresIn  int    `json:"expires_in"`  // seconds until expiration
}

// parEntry stores a pushed authorization request with its expiry.
type parEntry struct {
	Request   *PushedAuthorizationRequest
	ExpiresAt time.Time
}

const (
	parTTL              = 60 // seconds (RFC 9126: SHOULD be short-lived)
	parRequestURIPrefix = "urn:ietf:params:oauth:request_uri:"
)

var (
	parStore sync.Map // requestURI -> parEntry (fallback when Redis absent/unwritable)
	parCount atomic.Int64
)

// parMaxEntries bounds the in-memory fallback (#884 R75), mirroring the
// stateCount cap (#529 C1 R307): abandoned pushes accumulate until the
// reaper sweeps them.
const parMaxEntries = 100000

// parStoreRedis stores a PAR entry. (#884 R75) mirrors ciba (#201 R79):
// when Redis is present it is the system of record - no local shadow copy.
// The previous unconditional local Store meant every replica kept its own
// entry while parLoadRedis preferred the local map, so a request_uri
// consumed on replica B stayed replayable on replica A for the whole
// parTTL window, bypassing the Redis single-use semantics.
func (s *OAuthService) parStoreRedis(ctx context.Context, requestURI string, entry parEntry) error {
	if s.rdb != nil {
		if data, err := json.Marshal(entry); err == nil {
			if s.rdb.Set(ctx, "par:"+requestURI, data, parTTL*time.Second) == nil {
				return nil
			}
		}
	}
	// Fallback: no Redis / Redis write failed. Bound the map so unbounded
	// pushes cannot exhaust memory (#884 R75).
	if parCount.Load() >= parMaxEntries {
		return errors.Internal("par store full, try again", fmt.Errorf("parStore size limit reached"))
	}
	parStore.Store(requestURI, entry)
	parCount.Add(1)
	return nil
}

// parConsumeRedis atomically retrieves and deletes a PAR entry.
// (#884 R75) RFC 9126 single-use: the previous Load -> check -> Delete was
// a TOCTOU - two concurrent /authorize replays both loaded before either
// deleted, each receiving the full PAR parameters. Mirrors the stateStore
// canon (#175 R70): Redis GetDel first, LoadAndDelete for the fallback.
func (s *OAuthService) parConsumeRedis(ctx context.Context, requestURI string) (parEntry, bool) {
	if s.rdb != nil {
		if data, err := s.rdb.GetDel(ctx, "par:"+requestURI); err == nil && data != "" {
			var entry parEntry
			if json.Unmarshal([]byte(data), &entry) == nil {
				return entry, true
			}
		}
		// Redis miss (consumed on another replica, expired, or network
		// error): the local map only holds entries when Redis was absent
		// or failing at push time - check it as the fallback.
	}
	if val, loaded := parStore.LoadAndDelete(requestURI); loaded {
		parCount.Add(-1)
		return val.(parEntry), true
	}
	return parEntry{}, false
}

// PushAuthorizationRequest implements RFC 9126: stores auth params server-side
// and returns a request_uri reference. The /authorize endpoint can then look
// up the stored params using the request_uri.
func (s *OAuthService) PushAuthorizationRequest(ctx context.Context, req *PushedAuthorizationRequest) (*PushedAuthorizationResponse, error) {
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

	// 2. Validate redirect URI.
	if !client.ValidateRedirectURI(req.RedirectURI) {
		return nil, errors.InvalidArgument("redirect_uri not registered for client")
	}

	// 3. Validate response type.
	validRT := false
	for _, rt := range client.ResponseTypes {
		if rt == req.ResponseType {
			validRT = true
			break
		}
	}
	if !validRT {
		return nil, errors.InvalidArgument("unsupported response_type")
	}

	// 4. Generate request_uri and store.
	requestURI := parRequestURIPrefix + uuid.New().String()
	if err := s.parStoreRedis(ctx, requestURI, parEntry{
		Request:   req,
		ExpiresAt: time.Now().Add(parTTL * time.Second),
	}); err != nil {
		return nil, err
	}

	return &PushedAuthorizationResponse{
		RequestURI: requestURI,
		ExpiresIn:  parTTL,
	}, nil
}

// GetPushedAuthorizationRequest retrieves a pushed authorization request by its request_uri.
// Returns error if not found or expired.
func (s *OAuthService) GetPushedAuthorizationRequest(requestURI string) (*PushedAuthorizationRequest, error) {
	ctx := context.Background()
	if !strings.HasPrefix(requestURI, parRequestURIPrefix) {
		return nil, fmt.Errorf("invalid request_uri format")
	}

	// (#884 R75) atomic single-use consume (Redis GetDel / local
	// LoadAndDelete); even expired entries are removed by the consume.
	entry, ok := s.parConsumeRedis(ctx, requestURI)
	if !ok {
		return nil, fmt.Errorf("request_uri not found or expired")
	}
	if time.Now().After(entry.ExpiresAt) {
		return nil, fmt.Errorf("request_uri expired")
	}
	return entry.Request, nil
}

// verifyClientSecret is a helper that calls crypto.VerifyPassword.
func verifyClientSecret(plaintext, hash string) (bool, error) {
	return crypto.VerifyPassword(plaintext, hash)
}
