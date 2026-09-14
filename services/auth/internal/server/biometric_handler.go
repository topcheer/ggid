package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"log/slog"
)

// BiometricTemplate stores an encrypted biometric template.
type BiometricTemplate struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	TemplateEnc string     `json:"template_encrypted"`
	DeviceType  string     `json:"device_type"` // fingerprint, face, voice
	EnrolledAt  time.Time  `json:"enrolled_at"`
	VerifiedAt  *time.Time `json:"verified_at,omitempty"`
	VerifyCount int        `json:"verify_count"`
}

var (
	biometricMu sync.RWMutex
	biometrics  = make(map[string]*BiometricTemplate)
	bioKey      = loadEncryptionKey("BIOMETRIC_AES_KEY")
)

// POST /api/v1/auth/biometric/enroll — store encrypted biometric template.
// POST /api/v1/auth/biometric/verify — verify biometric against stored template.
func (h *Handler) handleBiometricEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID      string `json:"user_id"`
		TemplateB64 string `json:"template"` // base64-encoded raw template
		DeviceType  string `json:"device_type"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.UserID == "" || req.TemplateB64 == "" {
		writeError(w, http.StatusBadRequest, "user_id and template are required")
		return
	}
	// SECURITY (#242 R96): bind enrollment to the authenticated caller -
	// body user_id was verbatim, allowing enroll-as-victim.
	caller, ok := h.deviceFPCaller(r)
	// (#458 R245) cross-user enrollment = minting an auth factor for a
	// victim; tenant:admin is NOT global over the biometric store (zero
	// tenant attribution - #454 family), platform-only for others.
	if !ok || (caller != req.UserID && !hasPlatformAdminScope(r)) {
		writeError(w, http.StatusForbidden, "cannot enroll biometrics for another user")
		return
	}
	if req.DeviceType == "" {
		req.DeviceType = "fingerprint"
	}

	// Encrypt template
	rawTemplate, err := base64.StdEncoding.DecodeString(req.TemplateB64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid template encoding")
		return
	}
	// (#242 R96) cap the template: the 1MB body cap was the only bound, so
	// each enroll permanently retained ~1MB in the global map + PG.
	if len(rawTemplate) > 64<<10 {
		writeError(w, http.StatusBadRequest, "template too large (max 64KB)")
		return
	}
	encTemplate, err := encryptAESGCM(bioKey, rawTemplate)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encryption failed")
		return
	}

	tmpl := &BiometricTemplate{
		ID:          uuid.New().String(),
		UserID:      req.UserID,
		TemplateEnc: base64.StdEncoding.EncodeToString(encTemplate),
		DeviceType:  req.DeviceType,
		EnrolledAt:  time.Now().UTC(),
	}
	biometricMu.Lock()
	biometrics[tmpl.ID] = tmpl
	biometricMu.Unlock()

	// DB persistence
	// (#502 R289) the Exec error was discarded: 201 "enrolled" while the
	// factor lived only in memory and vanished on restart. On failure the
	// in-memory entry is compensated away before the honest 500.
	if h.pool != nil {
		_, derr := h.pool.Exec(r.Context(), `
			INSERT INTO auth_biometrics (id, user_id, template_hash, device_id, algorithm, enabled)
			VALUES ($1, $2, $3, $4, $5, true)
			ON CONFLICT (id) DO UPDATE SET template_hash = $3`,
			tmpl.ID, tmpl.UserID, tmpl.TemplateEnc, tmpl.DeviceType, "AES-GCM")
		if derr != nil {
			slog.Error("biometric enroll: DB persist failed - compensating memory entry", "error", derr)
			biometricMu.Lock()
			delete(biometrics, tmpl.ID)
			biometricMu.Unlock()
			writeError(w, http.StatusInternalServerError, "failed to persist biometric enrollment")
			return
		}
	} else if h.memMapRepo != nil {
		h.memMapRepo.StoreJSON(r.Context(), "auth_biometric_json", tmpl.ID, map[string]any{
			"id": tmpl.ID, "user_id": tmpl.UserID,
			"template_encrypted": tmpl.TemplateEnc,
			"device_type":        tmpl.DeviceType,
			"enrolled_at":        tmpl.EnrolledAt,
			"verify_count":       0,
		})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "enrolled",
		"template_id": tmpl.ID,
		"device_type": tmpl.DeviceType,
		"enrolled_at": tmpl.EnrolledAt.Format(time.RFC3339),
	})
}

func (h *Handler) handleBiometricVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID      string `json:"user_id"`
		TemplateB64 string `json:"template"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.UserID == "" || req.TemplateB64 == "" {
		writeError(w, http.StatusBadRequest, "user_id and template are required")
		return
	}
	// SECURITY (#242 R96): verify must authenticate the caller and only
	// confirm the caller's own template - an unauthenticated verify paired
	// with enroll-as-victim would confirm an attacker template as the
	// victim's factor.
	vcaller, vok := h.deviceFPCaller(r)
	// (#458 R245) cross-user verify is a biometric oracle; platform-only
	// for other users (tenant:admin not global - #454 family).
	if !vok || (vcaller != req.UserID && !hasPlatformAdminScope(r)) {
		writeError(w, http.StatusForbidden, "cannot verify biometrics for another user")
		return
	}

	// (#673 R60) the old handler-spanning global lock serialized ALL tenants'
	// biometric verification across DB QueryRow + two memMapRepo network
	// round-trips + AES-GCM decryption. Lock only the in-memory fallback
	// slice access (the Enroll path's pattern); IO and crypto run outside.

	// Find template for user — try DB first, then PG memMap, fall back to in-memory.
	var found *BiometricTemplate
	if h.pool != nil {
		var id, templateEnc, deviceType string
		err := h.pool.QueryRow(r.Context(), `
			SELECT id, template_hash, COALESCE(device_id, '') FROM auth_biometrics
			WHERE user_id = $1 AND enabled = true LIMIT 1`, req.UserID).Scan(&id, &templateEnc, &deviceType)
		if err == nil {
			found = &BiometricTemplate{ID: id, UserID: req.UserID, TemplateEnc: templateEnc, DeviceType: deviceType}
		}
	}
	if found == nil && h.memMapRepo != nil {
		// (#459 R249) user-keyed bounded read (was: full-table scan with
		// Go-side user match). This fallback is live whenever the primary
		// auth_biometrics row misses (mem-path enrollments, pool==nil).
		rows, err := h.memMapRepo.ListJSONByUser(r.Context(), "auth_biometric_json", req.UserID, 10)
		if err != nil {
			writeInternalError(w, "biometric list", err)
			return
		}
		for _, row := range rows {
			if uid, _ := row["user_id"].(string); uid == req.UserID {
				found = &BiometricTemplate{
					ID:          getString(row, "id"),
					UserID:      req.UserID,
					TemplateEnc: getString(row, "template_encrypted"),
					DeviceType:  getString(row, "device_type"),
					VerifyCount: getInt(row, "verify_count"),
				}
				break
			}
		}
	}
	if found == nil {
		biometricMu.RLock()
		for _, t := range biometrics {
			if t.UserID == req.UserID {
				found = t
				break
			}
		}
		biometricMu.RUnlock()
	}
	if found == nil {
		writeError(w, http.StatusNotFound, "no biometric template enrolled")
		return
	}

	// Decrypt stored template
	encData, _ := base64.StdEncoding.DecodeString(found.TemplateEnc)
	stored, err := decryptAESGCM(bioKey, encData)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "decryption failed")
		return
	}

	// Compare (in production: use fuzzy matching, not exact)
	provided, _ := base64.StdEncoding.DecodeString(req.TemplateB64)
	match := len(stored) == len(provided)
	if match {
		for i := range stored {
			if stored[i] != provided[i] {
				match = false
				break
			}
		}
	}

	if !match {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"verified": false,
			"reason":   "template_mismatch",
		})
		return
	}

	now := time.Now().UTC()
	// (#673 R60) counter bump on a shared in-memory template takes the brief
	// write lock; the StoreJSON network write runs OUTSIDE the critical
	// section (was: whole handler under one global lock).
	biometricMu.Lock()
	found.VerifiedAt = &now
	found.VerifyCount++
	biometricMu.Unlock()
	// PG write-through: update verify metadata
	if h.memMapRepo != nil {
		h.memMapRepo.StoreJSON(r.Context(), "auth_biometric_json", found.ID, map[string]any{
			"id": found.ID, "user_id": found.UserID,
			"template_encrypted": found.TemplateEnc,
			"device_type":        found.DeviceType,
			"enrolled_at":        found.EnrolledAt,
			"verified_at":        now, "verify_count": found.VerifyCount,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"verified":     true,
		"template_id":  found.ID,
		"device_type":  found.DeviceType,
		"verify_count": found.VerifyCount,
		"verified_at":  now.Format(time.RFC3339),
	})
}

func encryptAESGCM(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func decryptAESGCM(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, io.ErrUnexpectedEOF
	}
	return gcm.Open(nil, ciphertext[:nonceSize], ciphertext[nonceSize:], nil)
}
