package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type SecretStatus struct {
	ClientID      string     `json:"client_id"`
	CurrentSecret string     `json:"current_secret_preview"`
	OldSecret     string     `json:"old_secret_preview,omitempty"`
	GracePeriod   bool       `json:"grace_period"`
	GraceExpires  *time.Time `json:"grace_expires_at,omitempty"`
	RotatedAt     time.Time  `json:"rotated_at"`
}

var (
	secretStatusMu sync.RWMutex
	// (#228 R91) known limitation: process-local display metadata only
	// (rotated_at, masked prefix). The authoritative state is the
	// client_secret_hash column via UpdateClientSecret; after a restart or
	// on another instance, /secret-status reports the default shape.
	secretStatuses = make(map[string]*SecretStatus)
)

// POST /api/v1/oauth/clients/{id}/rotate-secret
// GET /api/v1/oauth/clients/{id}/secret-status
func handleClientSecretRotation(w http.ResponseWriter, r *http.Request, oauthSvc *service.OAuthService) {
	if !strings.Contains(r.URL.Path, "/rotate-secret") && !strings.Contains(r.URL.Path, "/secret-status") {
		// (#597 R33) single envelope: writeJSONError everywhere (this file
		// used to mix flat {"error":"str"}, hand-rolled nested
		// {"error":{code,message}}, and writeJSONError - one client saw
		// three schemas on the same route).
		writeJSONError(w, r, http.StatusNotFound, "not found")
		return
	}

	clientID := extractIDFromPath(r.URL.Path)

	// SECURITY: verify tenant context + client belongs to caller's tenant (P0)
	callerTenant := r.Header.Get("X-Tenant-ID")
	if callerTenant == "" {
		writeJSONError(w, r, http.StatusForbidden, "tenant context required")
		return
	}
	if oauthSvc == nil {
		writeJSONError(w, r, http.StatusServiceUnavailable, "service unavailable")
		return
	}
	// (#226 R90) GetClient reads tenant.FromContext - the raw r.Context()
	// never carries one (the wrapper's ctx is not propagated), so this
	// lookup used to fail "missing tenant context" -> 404 for EVERYONE,
	// making secret rotation a full denial (fail-closed, but broken).
	callerTenantID, perr := uuid.Parse(callerTenant)
	if perr != nil {
		writeJSONError(w, r, http.StatusForbidden, "invalid tenant context")
		return
	}
	client, err := oauthSvc.GetClientForAuth(tenant.WithContext(r.Context(), &tenant.Context{
		TenantID:       callerTenantID,
		IsolationLevel: tenant.IsolationShared,
	}), clientID)
	if err != nil || client == nil {
		writeJSONError(w, r, http.StatusNotFound, "client not found")
		return
	}
	if client.TenantID.String() != callerTenant {
		writeJSONError(w, r, http.StatusNotFound, "client not found")
		return
	}

	if strings.HasSuffix(r.URL.Path, "/secret-status") && r.Method == http.MethodGet {
		secretStatusMu.RLock()
		status, ok := secretStatuses[clientID]
		secretStatusMu.RUnlock()
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"client_id": clientID, "rotated_at": time.Time{}, "grace_period": false,
			})
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}

	if strings.HasSuffix(r.URL.Path, "/rotate-secret") && r.Method == http.MethodPost {
		// (#228 R91) REAL rotation. The previous body fabricated the whole
		// response: a uuid-concat "new_secret" no verification path accepts,
		// no old-secret check, no persistence - the old (possibly
		// compromised) secret stayed valid forever while answering 200
		// "rotated", and a fabricated 24h grace period claimed the old
		// secret remained valid. The old secret is now INVALID immediately.
		oldSecret := ""
		if r.Body != nil {
			var body struct {
				OldSecret string `json:"old_secret"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
				writeJSONError(w, r, http.StatusBadRequest, "invalid JSON body")
				return
			}
			oldSecret = body.OldSecret
		}
		newSecret, rerr := oauthSvc.RotateClientSecret(tenant.WithContext(r.Context(), &tenant.Context{
			TenantID:       callerTenantID,
			IsolationLevel: tenant.IsolationShared,
		}), callerTenantID, clientID, oldSecret)
		if rerr != nil {
			// (#239 R95) classify by GGIDError code; never echo the raw
			// error (repo/driver details are server-log only).
			if ge, ok := ggiderrors.AsGGIDError(rerr); ok {
				switch ge.Code {
				case ggiderrors.ErrUnauthenticated:
					writeJSONError(w, r, http.StatusUnauthorized, ge.Message)
				case ggiderrors.ErrNotFound:
					writeJSONError(w, r, http.StatusNotFound, ge.Message)
				case ggiderrors.ErrFailedPrecondition:
					// (#669 R58) concurrent rotation: the stored hash moved between
					// verify and write - honest 409 so the caller retries with the
					// current secret instead of trusting a silently-invalidated one.
					writeJSONError(w, r, http.StatusConflict, ge.Message)
				default:
					slog.Error("rotate-secret failed", "client_id", clientID, "error", rerr)
					writeJSONError(w, r, http.StatusInternalServerError, "secret rotation failed")
				}
				return
			}
			slog.Error("rotate-secret failed", "client_id", clientID, "error", rerr)
			writeJSONError(w, r, http.StatusInternalServerError, "secret rotation failed")
			return
		}
		rotatedAt := time.Now().UTC()
		status := &SecretStatus{
			ClientID:      clientID,
			CurrentSecret: newSecret[:8] + "****",
			OldSecret:     "invalidated",
			GracePeriod:   false,
			RotatedAt:     rotatedAt,
		}
		secretStatusMu.Lock()
		secretStatuses[clientID] = status
		secretStatusMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "rotated",
			"client_id":  clientID,
			"new_secret": newSecret,
			"note":       "the old secret is invalidated immediately; store the new secret now",
			"rotated_at": rotatedAt.Format(time.RFC3339),
		})
		return
	}

	writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
}

func extractIDFromPath(path string) string {
	path = strings.TrimPrefix(path, "/api/v1/oauth/clients/")
	path = strings.TrimSuffix(path, "/rotate-secret")
	path = strings.TrimSuffix(path, "/secret-status")
	return strings.TrimSuffix(path, "/")
}
