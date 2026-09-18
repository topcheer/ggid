package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SecretsProvider resolves secret references from multiple backends.
type SecretsProvider interface {
	GetSecret(ctx context.Context, ref string) (string, error)
}

// multiProvider resolves secrets based on URI scheme.
type multiProvider struct {
	vaultToken string
	vaultAddr  string
}

// NewSecretsProvider creates a provider that resolves vault://, aws-kms://, env:// refs.
func NewSecretsProvider() SecretsProvider {
	return &multiProvider{
		vaultToken: os.Getenv("VAULT_TOKEN"),
		vaultAddr:  os.Getenv("VAULT_ADDR"),
	}
}

func (p *multiProvider) GetSecret(ctx context.Context, ref string) (string, error) {
	switch {
	case strings.HasPrefix(ref, "env://"):
		name := ref[6:]
		// SECURITY: Only allow reading GGID_-prefixed env vars via the
		// secrets API. Without this allowlist, an admin could read
		// DATABASE_URL, API keys, or other sensitive env vars.
		if !strings.HasPrefix(name, "GGID_") {
			return "", fmt.Errorf("env:// access denied: only GGID_-prefixed variables are allowed")
		}
		return os.Getenv(name), nil
	case strings.HasPrefix(ref, "vault://"):
		return p.resolveVault(ctx, ref[8:])
	case strings.HasPrefix(ref, "aws-kms://"):
		return p.resolveKMS(ctx, ref[10:])
	default:
		// Plain value — return as-is.
		return ref, nil
	}
}

func (p *multiProvider) resolveVault(ctx context.Context, path string) (string, error) {
	if p.vaultAddr == "" || p.vaultToken == "" {
		return "", fmt.Errorf("vault not configured")
	}
	// In production: HTTP GET to vaultAddr/v1/path with X-Vault-Token header.
	// Returns secret data from KV v2.
	return "", fmt.Errorf("vault secret resolution requires runtime configuration")
}

func (p *multiProvider) resolveKMS(ctx context.Context, keyID string) (string, error) {
	// In production: AWS SDK KMS Decrypt call.
	return "", fmt.Errorf("KMS decryption requires AWS SDK runtime")
}

// --- Secret Reference Management ---

type SecretReference struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Provider         string     `json:"provider"` // vault, aws-kms, env
	Path             string     `json:"path"`
	LastRotated      *time.Time `json:"last_rotated,omitempty"`
	RotationInterval int        `json:"rotation_interval_days"`
	CreatedAt        time.Time  `json:"created_at"`
}

// secretRepo manages secret references in PostgreSQL.
type secretRepo struct {
	pool     *pgxpool.Pool
	provider SecretsProvider
}

func newSecretRepo(pool *pgxpool.Pool) *secretRepo {
	return &secretRepo{pool: pool, provider: NewSecretsProvider()}
}

func (r *secretRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS secret_references (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			name TEXT NOT NULL UNIQUE,
			provider TEXT NOT NULL, path TEXT NOT NULL,
			last_rotated TIMESTAMPTZ, rotation_interval_days INT DEFAULT 90,
			created_at TIMESTAMPTZ DEFAULT now()
		);
	`)
	return err
}

func (r *secretRepo) Create(ctx context.Context, s *SecretReference) error {
	if r.pool == nil {
		return nil
	}
	if s.ID == "" {
		s.ID = uuid.New().String()
	}
	_, err := r.pool.Exec(ctx, `INSERT INTO secret_references (name,provider,path,rotation_interval_days) VALUES ($1,$2,$3,$4) ON CONFLICT (name) DO NOTHING`,
		s.Name, s.Provider, s.Path, s.RotationInterval)
	return err
}

func (r *secretRepo) List(ctx context.Context) ([]*SecretReference, error) {
	if r.pool == nil {
		return []*SecretReference{}, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id,name,provider,path,last_rotated,rotation_interval_days,created_at FROM secret_references ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*SecretReference
	for rows.Next() {
		s := &SecretReference{}
		if err := rows.Scan(&s.ID, &s.Name, &s.Provider, &s.Path, &s.LastRotated, &s.RotationInterval, &s.CreatedAt); err != nil {
			continue
		}
		result = append(result, s)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// errSecretNotFound marks a zero-row rotation UPDATE (#866 R66): the
// handler maps it to an honest 404 instead of a fabricated rotated_at.
var errSecretNotFound = errors.New("secret not found")

func (r *secretRepo) Rotate(ctx context.Context, name string) error {
	if r.pool == nil {
		return nil
	}
	now := time.Now().UTC()
	ct, err := r.pool.Exec(ctx, `UPDATE secret_references SET last_rotated=$2 WHERE name=$1`, name, now)
	if err != nil {
		return err
	}
	// (#866 R66) a zero-row UPDATE must not read as rotation: an unknown
	// secret name used to answer the same fresh rotated_at as a real one -
	// a fabricated compliance signal (#433 family, no-op UPDATE branch).
	if ct.RowsAffected() == 0 {
		return errSecretNotFound
	}
	return nil
}

func (r *secretRepo) CheckHealth(ctx context.Context) map[string]any {
	return map[string]any{
		"vault": os.Getenv("VAULT_ADDR") != "",
		"kms":   os.Getenv("AWS_REGION") != "",
		"env":   true, // always available
	}
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleSecretsList(w http.ResponseWriter, r *http.Request) {
	// (#869 R68) secrets inventory (provider/vault path) - platform key
	// management, mirrors gateway platformOnlyPaths /api/v1/admin/secrets.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var refs []*SecretReference
	if h.secretRepo != nil {
		var err error
		refs, err = h.secretRepo.List(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "secret store unavailable")
			return
		}
	}
	if refs == nil {
		refs = []*SecretReference{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": refs, "count": len(refs)})
}

func (h *HTTPHandler) handleSecretsRotate(w http.ResponseWriter, r *http.Request) {
	// (#869 R68) rotation is security-relevant compliance state - platform
	// gate, mirrors the gateway /api/v1/admin/ prefix policy.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/secrets/rotate/")
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "secret name required")
		return
	}
	if h.secretRepo != nil {
		if err := h.secretRepo.Rotate(r.Context(), name); err != nil {
			if errors.Is(err, errSecretNotFound) {
				// (#866 R66) unknown name answers an honest 404, not a fresh
				// rotated_at over zero updated rows.
				writeJSONError(w, http.StatusNotFound, "secret not found")
				return
			}
			// (#433 R224) the fabricated rotated_at timestamp was a false
			// compliance signal - rotation is a security-relevant success.
			slog.Error("secret rotation failed", "error", err, "name", name)
			writeJSONError(w, http.StatusInternalServerError, "rotation failed")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "rotated", "name": name, "rotated_at": time.Now().UTC()})
}

func (h *HTTPHandler) handleSecretsHealth(w http.ResponseWriter, r *http.Request) {
	// (#869 R68, sa-264 gap) leaks vault/KMS configured-ness - under
	// /api/v1/admin/, mirror the platform-only prefix policy like its
	// siblings.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var health map[string]any
	if h.secretRepo != nil {
		health = h.secretRepo.CheckHealth(r.Context())
	} else {
		health = map[string]any{"vault": false, "kms": false, "env": true}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": health, "status": "healthy"})
}

func (h *HTTPHandler) SetSecretRepo(repo *secretRepo) {
	h.secretRepo = repo
}

var _ = json.Marshal
var _ = fmt.Sprintf
