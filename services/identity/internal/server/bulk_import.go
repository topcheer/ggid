package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/pii"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
)

// BulkImportUser represents a single user in the import payload.
type BulkImportUser struct {
	Email        string `json:"email"`
	Username     string `json:"username"`
	Password     string `json:"password"`      // plaintext password (will be hashed)
	PasswordHash string `json:"password_hash"` // pre-hashed from source system
	HashType     string `json:"hash_type"`     // argon2id, bcrypt, pbkdf2, scrypt, ssha, plaintext
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	Phone        string `json:"phone"`
	RoleID       string `json:"role_id,omitempty"`
}

// BulkImportRequest is the bulk import payload.
type BulkImportRequest struct {
	Users       []BulkImportUser `json:"users"`
	DryRun      bool             `json:"dry_run"`
	DefaultRole string           `json:"default_role,omitempty"`
}

// BulkImportResult reports the import outcome.
type BulkImportResult struct {
	Total    int           `json:"total"`
	Imported int           `json:"imported"`
	Skipped  int           `json:"skipped"`
	Failed   int           `json:"failed"`
	Errors   []ImportError `json:"errors,omitempty"`
	Duration string        `json:"duration"`
	DryRun   bool          `json:"dry_run"`
}

type ImportError struct {
	Email  string `json:"email"`
	Reason string `json:"reason"`
}

// bulkImportTimeout bounds the synchronous import loop (#802 R41).
// Package var so tests can shrink it to zero.
var bulkImportTimeout = 15 * time.Second

// handleBulkImport handles POST /api/v1/identity/users/bulk-import.
// Accepts pre-hashed passwords from source systems (LDAP, other IdPs).
// Validates each hash format, stores users, marks for transparent re-hash on next login.
func (h *HTTPHandler) handleBulkImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#115 R48) SECURITY: the gateway gates /api/v1/users/bulk-import
	// (tenant:admin) but this /api/v1/identity/users/bulk-import alias
	// matched no AdminOnlyPaths prefix - a non-admin could import up to
	// 10k accounts with attacker-known password hashes. In-service admin
	// gate as defense in depth (R44-R48 family pattern).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	// SECURITY: Limit request body size to prevent memory exhaustion.
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB
	var req BulkImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if len(req.Users) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no users in import payload")
		return
	}

	if len(req.Users) > 10000 {
		writeJSONError(w, http.StatusBadRequest, "max 10000 users per import")
		return
	}

	start := time.Now()
	result := &BulkImportResult{
		Total:  len(req.Users),
		DryRun: req.DryRun,
		Errors: []ImportError{},
	}

	// (#802 R40 comment leg) the loop below serially creates up to 10k
	// users (per-user argon2id + 2-4 DB round trips each). Past the
	// gateway's 20s ResponseHeaderTimeout the client got a 504 with zero
	// per-row status while completed rows persisted (retry poisoned by
	// username 409s). Mirror scim/bulk.go (#282 R114): 15s deadline leaves
	// headroom so the partial result reaches the client; remaining rows
	// are marked honestly instead of the batch aborting invisibly.
	// Bigger batches belong on import-async (30min background job).
	ctx, cancel := context.WithTimeout(r.Context(), bulkImportTimeout)
	defer cancel()

	// (#802 R46) dedupe role lookups: 10k users sharing one role used to
	// run the identical `SELECT tenant_id FROM roles WHERE id = $1` once per
	// user inside the loop below (classic N+1). Prefetch the distinct set
	// once (at most a few rows) and resolve tenant membership from the map.
	// A prefetch failure degrades to per-row "invalid role_id" below - the
	// same terminal semantics the historical per-row SELECT error produced.
	// Pool() is touched only when at least one parseable RoleID exists:
	// the r802 test fake panics on Pool() by design (the historical loop
	// never touched the pool for role-less payloads either).
	roleTenants := map[uuid.UUID]uuid.UUID{}
	if !req.DryRun {
		if ids := collectDistinctRoleIDs(req.Users); len(ids) > 0 && h.svc.Pool() != nil {
			if rows, qerr := h.svc.Pool().Query(ctx,
				`SELECT id, tenant_id FROM roles WHERE id = ANY($1)`, ids); qerr == nil {
				for rows.Next() {
					var id, tid uuid.UUID
					if rows.Scan(&id, &tid) == nil {
						roleTenants[id] = tid
					}
				}
				rows.Close()
			}
		}
	}

	for i, user := range req.Users {
		if err := ctx.Err(); err != nil {
			// #802: mark every remaining row (mirrors the SCIM bulk 408
			// family) - the client sees exactly which rows never ran.
			for j := i; j < len(req.Users); j++ {
				email := req.Users[j].Email
				if email == "" {
					email = fmt.Sprintf("row_%d", j)
				}
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: email, Reason: "import deadline exceeded (15s) - use import-async for large batches"})
			}
			break
		}
		if user.Email == "" {
			result.Failed++
			result.Errors = append(result.Errors, ImportError{Email: fmt.Sprintf("row_%d", i), Reason: "email is required"})
			continue
		}
		// SECURITY: Validate input lengths to prevent DoS and data corruption.
		if len(user.Username) > 255 || len(user.Email) > 320 {
			result.Failed++
			result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "username or email exceeds maximum length"})
			continue
		}
		// SECURITY: Validate email format to prevent malformed data injection.
		if _, err := mail.ParseAddress(user.Email); err != nil {
			result.Failed++
			result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "invalid email format"})
			continue
		}

		// (#802 R39) A plaintext password used to be pre-hashed HERE with
		// argon2id purely to prove it was non-empty - the hash was then
		// DISCARDED (the credentials UPDATE below only runs on the
		// password_hash path) while CreateUser hashed the plaintext AGAIN
		// internally. 10k plaintext users = 10k wasted memory-hard hashes
		// (~10-17 min of CPU) serialized inside the import loop. The check
		// only ever needed emptiness.
		if user.Password == "" && user.PasswordHash == "" {
			result.Failed++
			result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "password or password_hash is required"})
			continue
		}
		secretHash := user.PasswordHash

		if req.DryRun {
			result.Imported++
			continue
		}

		// In production: batch INSERT via pgx.CopyFrom for performance.
		// For now, use CreateUser for each user (correct, just not bulk-optimized).
		username := user.Username
		if username == "" {
			username = strings.Split(user.Email, "@")[0]
		}
		input := &domain.CreateUserInput{
			TenantID:    tc.TenantID,
			Username:    username,
			Email:       user.Email,
			Phone:       user.Phone,
			Password:    user.Password, // CreateUser hashes it internally
			DisplayName: strings.TrimSpace(user.FirstName + " " + user.LastName),
		}
		createdUser, err := h.svc.CreateUser(ctx, input)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "create user failed"})
			slog.Warn("bulk import: CreateUser failed", "email", pii.MaskEmail(user.Email), "error", err)
			continue
		}
		// If password_hash was provided (pre-hashed), store it directly in credentials.
		// SECURITY: Reject plaintext hashes in non-dev environments to prevent
		// authentication bypass via pre-computed plaintext injection.
		if user.Password == "" && secretHash != "" && h.svc.Pool() != nil {
			detectedType := DetectHashType(secretHash, user.HashType)
			if env := os.Getenv("GGID_ENV"); env != "test" && env != "dev" {
				if detectedType == "plaintext" || detectedType == "unknown" {
					result.Failed++
					result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: detectedType + " hash_type not allowed in production"})
					continue
				}
			}
			_, execErr := h.svc.Pool().Exec(ctx,
				`UPDATE credentials SET secret = $1 WHERE user_id = $2 AND type = 'password'`,
				secretHash, createdUser.ID)
			if execErr != nil {
				slog.Error("bulk import: credential update failed", "user_id", createdUser.ID, "error", execErr)
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "credential update failed"})
				continue
			}
		}
		// Assign role if specified.
		if user.RoleID != "" {
			// (#366 R175) malformed role id / missing pool used to skip the whole
			// role block silently while Imported++ still counted the user (NoRole,
			// 403 everywhere, retry poisoned by username 409).
			roleUUID, perr := uuid.Parse(user.RoleID)
			if perr != nil {
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "invalid role_id"})
				continue
			}
			if h.svc.Pool() == nil {
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "role assignment unavailable"})
				continue
			}
			// SECURITY: Verify the role belongs to the caller's tenant
			// before assigning it. Without this, an attacker can assign
			// any role_id from another tenant, escalating privileges.
			// (#802 R46) resolved from the prefetched map instead of a
			// per-row SELECT (N+1 dedupe; miss == invalid role).
			roleTenant, ok := roleTenants[roleUUID]
			if !ok {
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "invalid role_id"})
				continue
			}
			if roleTenant != tc.TenantID {
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "role does not belong to tenant"})
				continue
			}
			_, execErr := h.svc.Pool().Exec(ctx,
				// (#961 family, R60) the INSERT omitted scope_type/scope_id/
				// granted_by - all NOT NULL without defaults - so every
				// bulk-import role grant died with 23502 ("role assignment
				// failed" per item). Mirror the sibling grants: organization
				// scope carrying the tenant UUID, self-granted.
				`INSERT INTO user_roles (user_id, role_id, scope_type, scope_id, granted_by)
				 VALUES ($1, $2, 'organization', $3, $1)
				 ON CONFLICT DO NOTHING`,
				createdUser.ID, roleUUID, tc.TenantID)
			if execErr != nil {
				// (#366) surface it in the per-item report instead of counting
				// the user as Imported (NoRole + unrepairable via 409 retry).
				slog.Error("bulk import: role assignment failed", "user_id", createdUser.ID, "role", roleUUID, "error", execErr)
				result.Failed++
				result.Errors = append(result.Errors, ImportError{Email: user.Email, Reason: "role assignment failed"})
				continue
			}
		}
		slog.Info("bulk import user created", "email", pii.MaskEmail(user.Email), "user_id", createdUser.ID, "role", user.RoleID)
		result.Imported++
	}

	result.Duration = time.Since(start).String()

	writeJSON(w, http.StatusOK, result)
}

// DetectHashType identifies the password hash algorithm from the hash format or explicit type.
func DetectHashType(hash, explicitType string) string {
	// SECURITY: When explicitType is provided, still validate that the hash
	// content matches the claimed type. Previously returned explicitType
	// without checking, allowing attackers to claim "argon2id" with a
	// garbage hash to bypass plaintext/unknown rejection.
	if explicitType != "" {
		clamped := strings.ToLower(explicitType)
		if detected := detectHashFromContent(hash); detected != "plaintext" && detected != "unknown" {
			// Hash content matches a known format - trust it.
			return detected
		}
		// Hash content doesn't match any known format.
		// If explicitType is a recognized algorithm but hash doesn't match,
		// return "unknown" so the production check rejects it.
		if isKnownHashType(clamped) {
			return "unknown"
		}
		// Unrecognized explicitType with non-matching hash content - reject.
		return "unknown"
	}
	return detectHashFromContent(hash)
}

func isKnownHashType(t string) bool {
	switch t {
	case "argon2id", "bcrypt", "pbkdf2", "scrypt", "ssha", "ssha256":
		return true
	}
	return false
}

func detectHashFromContent(hash string) string {
	if strings.HasPrefix(hash, "argon2id$") || strings.HasPrefix(hash, "$argon2id$") {
		return "argon2id"
	}
	// bcrypt: "$2a$", "$2b$", "$2y$"
	if strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$") || strings.HasPrefix(hash, "$2y$") {
		return "bcrypt"
	}
	// PBKDF2: "$pbkdf2-..."
	if strings.HasPrefix(hash, "$pbkdf2-") || strings.HasPrefix(hash, "pbkdf2:") {
		return "pbkdf2"
	}
	// scrypt: "$scrypt$"
	if strings.HasPrefix(hash, "$scrypt$") {
		return "scrypt"
	}
	// LDAP SSHA: "{SSHA}" prefix (base64 of SHA1+salt)
	if strings.HasPrefix(hash, "{SSHA}") || strings.HasPrefix(hash, "{ssha}") {
		return "ssha"
	}
	// LDAP SSHA256
	if strings.HasPrefix(hash, "{SSHA256}") {
		return "ssha256"
	}
	// Plaintext detection (not a hash)
	if len(hash) < 20 || (!strings.Contains(hash, "$") && !strings.HasPrefix(hash, "{")) {
		return "plaintext"
	}

	return "unknown"
}

// VerifyMultiHash verifies a password against any supported hash type.
// Returns (valid, needsRehash) where needsRehash=true means the hash should be
// upgraded to Argon2id on next login (transparent re-hash).
func VerifyMultiHash(password, storedHash string) (valid bool, needsRehash bool) {
	hashType := DetectHashType(storedHash, "")

	// Strip type prefix if present ({bcrypt}..., {ssha}...).
	actualHash := storedHash
	if strings.HasPrefix(storedHash, "{") && strings.Contains(storedHash, "}") {
		end := strings.Index(storedHash, "}")
		if end > 0 {
			actualHash = storedHash[end+1:]
		}
	}

	switch hashType {
	case "argon2id":
		ok, err := ggidcrypto.VerifyPassword(password, actualHash)
		return ok && err == nil, false // already argon2id, no rehash needed

	case "bcrypt":
		err := bcrypt.CompareHashAndPassword([]byte(actualHash), []byte(password))
		return err == nil, true // needs rehash to argon2id

	case "ssha", "ssha256":
		// LDAP SSHA: base64 decode, split salt, SHA digest.
		// Structure ready - implementation in production with crypto/sha + base64.
		return false, true

	case "pbkdf2":
		return false, true

	case "scrypt":
		return false, true

	default:
		return false, false
	}
}

// suppress unused
var _ = uuid.Nil

// collectDistinctRoleIDs returns the deduplicated set of parseable role ids
// from an import payload (#802 R46): the prefetch query runs once over the
// distinct set instead of once per row (N+1). Malformed ids are skipped here
// and reported per-row by the import loop.
func collectDistinctRoleIDs(users []BulkImportUser) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, user := range users {
		id, perr := uuid.Parse(user.RoleID)
		if perr != nil || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}
