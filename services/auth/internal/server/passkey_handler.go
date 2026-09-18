package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type PasskeyRegistrationSession struct {
	SessionID string    `json:"session_id"`
	UserID    string    `json:"user_id"`
	Challenge string    `json:"challenge"`
	RPID      string    `json:"rp_id"`
	CreatedAt time.Time `json:"created_at"`
	Status    string    `json:"status"`
}

type PasskeyAuthSession struct {
	SessionID string    `json:"session_id"`
	Challenge string    `json:"challenge"`
	RPID      string    `json:"rp_id"`
	CreatedAt time.Time `json:"created_at"`
	Status    string    `json:"status"`
}

type PasskeyCredential struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	PublicKey string    `json:"public_key"`
	Counter   int       `json:"counter"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

var (
	pkRegSessions  = make(map[string]*PasskeyRegistrationSession)
	pkAuthSessions = make(map[string]*PasskeyAuthSession)
	pkCredentials  = make(map[string]*PasskeyCredential)
	pkMu           sync.RWMutex
	pkSeq          int
)

// resolveWebAuthnRPID reads RP ID from sys_config DB table first, falls back to env.
// Returns error if neither source provides a value.
// (#484 R274) ctx param: was a fresh context.Background() on every WebAuthn
// ceremony - uncancellable after client disconnect.
func resolveWebAuthnRPID(ctx context.Context, h *Handler) (string, error) {
	// 1. Try DB
	if h.pool != nil {
		var configJSON []byte
		err := h.pool.QueryRow(ctx,
			`SELECT value::text FROM sys_config WHERE key = 'webauthn_config'`).Scan(&configJSON)
		if err == nil && len(configJSON) > 0 {
			var cfg struct {
				RPID string `json:"rp_id"`
			}
			if json.Unmarshal(configJSON, &cfg) == nil && cfg.RPID != "" {
				return cfg.RPID, nil
			}
		}
	}
	// 2. Fallback to env
	if rpID := os.Getenv("WEBAUTHN_RP_ID"); rpID != "" {
		return rpID, nil
	}
	return "", fmt.Errorf("WebAuthn RP ID not configured — set via /api/v1/system/config or WEBAUTHN_RP_ID env")
}

// resolveRPIDForConfig returns RP ID for display purposes (no error).
func resolveRPIDForConfig(h *Handler) string {
	// Display-only helper; short bounded query.
	rpID, err := resolveWebAuthnRPID(context.Background(), h)
	if err != nil {
		return ""
	}
	return rpID
}

func (h *Handler) handlePasskeyRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeError(w, http.StatusBadRequest, "credential id required")
		return
	}
	id := parts[len(parts)-1]

	// Get tenant from context for isolation
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "tenant context required")
		return
	}

	// Extract user ID from JWT for ownership verification
	userID := ""
	authHeader := r.Header.Get("Authorization")
	if tokenStr := strings.TrimPrefix(authHeader, "Bearer "); tokenStr != authHeader {
		claims := jwt.MapClaims{}
		_, parseErr := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		})
		if parseErr == nil {
			userID, _ = claims["sub"].(string)
		}
	}

	// Revoke - must verify tenant AND user ownership (#406 R209): the
	// extracted userID was never used, so any tenant user could revoke
	// anyone's passkey (the memory branch checked ownership - the DB path
	// just missed the predicate). Fail closed before either store when the
	// caller id could not be established.
	if userID == "" {
		writeError(w, http.StatusForbidden, "authenticated caller required")
		return
	}
	if h.pool != nil {
		tag, err := h.pool.Exec(r.Context(), `
			UPDATE auth_passkey_credentials SET revoked = true
			WHERE id = $1 AND tenant_id = $2 AND user_id = $3`, id, tc.TenantID, userID)
		if err != nil {
			writeInternalError(w, "passkey revoke", err)
			return
		}
		if tag.RowsAffected() == 0 {
			// Either passkey doesn't exist or doesn't belong to this tenant
			writeError(w, http.StatusNotFound, "passkey not found")
			return
		}
	} else {
		// In-memory fallback - verify ownership by user ID from JWT
		pkMu.Lock()
		defer pkMu.Unlock()
		cred, ok := pkCredentials[id]
		if !ok || cred.UserID != userID {
			writeError(w, http.StatusNotFound, "passkey not found")
			return
		}
		cred.Revoked = true
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "revoked", "id": id})
}

func (h *Handler) handlePasskeyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Get tenant context for isolation
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "tenant context required")
		return
	}

	// (#406 R209) scope to the caller (both DB and in-memory paths): user_id
	// used to be an OPTIONAL filter, so an empty query enumerated every
	// tenant user's credential ids - the exact primitive the revoke arm
	// needed. Self-listing only; admins list via the webauthn admin surface.
	caller := r.Header.Get("X-User-ID")
	if caller == "" {
		writeError(w, http.StatusForbidden, "authenticated caller required")
		return
	}

	// Query from DB
	if h.pool != nil {
		query := `
			SELECT id, credential_id, device_name, platform, created_at,
			       COALESCE(last_used, created_at), transports::text, backup_eligible
			FROM auth_passkey_credentials
			WHERE revoked = false AND tenant_id = $1 AND user_id = $2`
		args := []any{tc.TenantID, caller}
		query += ` ORDER BY created_at DESC`

		rows, err := h.pool.Query(r.Context(), query, args...)
		if err != nil {
			writeInternalError(w, "passkey list", err)
			return
		}
		defer rows.Close()

		passkeys := []map[string]any{}
		for rows.Next() {
			var id, credID, deviceName, platform string
			var createdAt, lastUsed time.Time
			var transportsStr string
			var backupEligible bool
			if err := rows.Scan(&id, &credID, &deviceName, &platform, &createdAt, &lastUsed, &transportsStr, &backupEligible); err != nil {
				// (#867 R67) swallowed rows made credentials silently vanish from
				// the list (R64-family miss in this handler).
				writeInternalError(w, "passkey list", err)
				return
			}
			var transports []string
			_ = json.Unmarshal([]byte(transportsStr), &transports)
			passkeys = append(passkeys, map[string]any{
				"id":              id,
				"device_name":     deviceName,
				"platform":        platform,
				"credential_id":   credID,
				"created_at":      createdAt,
				"last_used":       lastUsed,
				"transports":      transports,
				"backup_eligible": backupEligible,
				"sync_status":     "synced",
			})
		}
		if err := rows.Err(); err != nil {
			// (#867 R67) truncated list posed as the complete credential set.
			writeInternalError(w, "passkey list", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"passkeys": passkeys, "total": len(passkeys)})
		return
	}

	// Fallback to in-memory
	pkMu.RLock()
	defer pkMu.RUnlock()
	passkeys := []map[string]any{}
	for _, c := range pkCredentials {
		if !c.Revoked && c.UserID == caller {
			passkeys = append(passkeys, map[string]any{
				"id": c.ID, "device_name": "", "platform": "",
				"credential_id": c.ID, "created_at": c.CreatedAt,
			})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"passkeys": passkeys, "total": len(passkeys)})
}

func fmtPKID(n int) string {
	const hex = "0123456789abcdef"
	if n == 0 {
		return "pk_0"
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{hex[n%16]}, buf...)
		n /= 16
	}
	return "pk_" + string(buf)
}

// --- map[string]any type-assertion helpers ---

func getString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		switch s := v.(type) {
		case string:
			return s
		case fmt.Stringer:
			return s.String()
		default:
			return fmt.Sprintf("%v", v)
		}
	}
	return ""
}

func getInt(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case int:
			return n
		case int64:
			return int(n)
		case float64:
			return int(n)
		case json.Number:
			i, _ := n.Int64()
			return int(i)
		}
	}
	return 0
}

func getBool(m map[string]any, key string) bool {
	if v, ok := m[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

// generateChallenge creates a cryptographically random challenge for WebAuthn.
func generateChallenge() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// Fallback to UUID-based (still unique, just not crypto-random)
		return base64.StdEncoding.EncodeToString([]byte(uuid.New().String()))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// hasAdminScope removed — admins cannot enroll passkeys for other users.
// Private keys live on the user's device and cannot be created by anyone else.
