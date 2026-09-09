package httpserver

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// NOTE: This handler uses Ed25519 (classic cryptography), NOT post-quantum cryptography.
// The endpoint paths retain "pqc" for backward API compatibility, but the algorithm
// field correctly reports "Ed25519". When ML-DSA (FIPS 205) becomes available in
// Go's standard library or via cloudflare/circl, this should be migrated to true PQC.
// See: docs/guides/post-quantum-crypto-migration.md

// IntegritySignature tracks a cryptographic signature over an audit log batch.
type IntegritySignature struct {
	BatchID    string `json:"batch_id"`
	Signature  string `json:"signature"`
	Algorithm  string `json:"algorithm"`
	SignedAt   string `json:"signed_at"`
	EventCount int    `json:"event_count"`
}

var (
	sigCache    sync.Map // key: batchID (string), value: *IntegritySignature
	classicPub  ed25519.PublicKey
	classicPriv ed25519.PrivateKey
)

// (#459 R252) sigCache only ever grew (one entry per sign call, no eviction;
// the sole storage in nil-pool deployments). Cap mirrors the deviceFP
// EnforceDeviceFPCap precedent: atomic counter, evict oldest-by-SignedAt
// down to the low-water mark when the high-water mark is crossed.
var sigCacheCount atomic.Int64

func sigCacheEnforceCap() {
	if sigCacheCount.Load() <= 1000 {
		return
	}
	type ent struct {
		id string
		ts time.Time
		v  *IntegritySignature // stored value: CompareAndDelete matches VALUES
	}
	var all []ent
	sigCache.Range(func(k, v any) bool {
		if sig, ok := v.(*IntegritySignature); ok {
			ts, _ := time.Parse(time.RFC3339, sig.SignedAt)
			all = append(all, ent{id: k.(string), ts: ts, v: sig})
		}
		return true
	})
	sort.Slice(all, func(i, j int) bool { return all[i].ts.Before(all[j].ts) })
	for i := 0; i < len(all)-800 && i < len(all); i++ {
		// sa-150: the old-value comparator must be the STORED *IntegritySignature,
		// not the key string (key-as-old is a silent no-op).
		if sigCache.CompareAndDelete(all[i].id, all[i].v) {
			sigCacheCount.Add(-1)
		}
	}
}

func init() {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	classicPub, classicPriv = pub, priv
}

// POST /api/v1/audit/integrity/sign-pqc — sign audit log batch with Ed25519.
// NOTE: Uses Ed25519 (classic), not post-quantum. Algorithm field reports "Ed25519".
// Body: {"batch_data": "...", "event_count": N}
func (s *HTTPServer) handlePQCSign(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		BatchData  string `json:"batch_data"`
		EventCount int    `json:"event_count"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.BatchData == "" {
		req.BatchData = time.Now().UTC().String()
	}

	sig := ed25519.Sign(classicPriv, []byte(req.BatchData))
	batchID := uuid.New().String()

	record := &IntegritySignature{
		BatchID:    batchID,
		Signature:  base64.StdEncoding.EncodeToString(sig),
		Algorithm:  "Ed25519", // Honest: NOT post-quantum. Migrate to ML-DSA when available.
		SignedAt:   time.Now().UTC().Format(time.RFC3339),
		EventCount: req.EventCount,
	}

	sigCache.Store(batchID, record)
	sigCacheCount.Add(1)
	sigCacheEnforceCap()
	if s.memMapRepo2 != nil {
		s.memMapRepo2.StoreJSON(r.Context(), "audit_sig_records", batchID, map[string]any{
			"batch_id":    record.BatchID,
			"signature":   record.Signature,
			"algorithm":   record.Algorithm,
			"signed_at":   record.SignedAt,
			"event_count": record.EventCount,
		})
	}

	writeJSON(w, http.StatusOK, record)
}

// GET /api/v1/audit/integrity/verify-pqc?batch_id=X&batch_data=Y
// NOTE: Verifies Ed25519 signatures, NOT post-quantum.
func (s *HTTPServer) handlePQCVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	batchID := r.URL.Query().Get("batch_id")
	batchData := r.URL.Query().Get("batch_data")

	// Try cache first (covers test fallback when pool is nil)
	v, ok := sigCache.Load(batchID)
	if !ok && s.memMapRepo2 != nil {
		// (#459 R250) primary-key direct read: the sign endpoint writes rows
		// keyed BY batchID (StoreJSON ... batchID), so the previous
		// full-table ListJSON + Go-side id/batch_id match was a linear scan
		// per verification for an O(1) lookup.
		if row, gerr := s.memMapRepo2.GetJSON(r.Context(), "audit_sig_records", batchID); gerr == nil && row != nil {
			eventCount := 0
			if n, ok2 := row["event_count"].(float64); ok2 {
				eventCount = int(n)
			}
			v = &IntegritySignature{
				BatchID:    amGetString(row, "batch_id"),
				Signature:  amGetString(row, "signature"),
				Algorithm:  amGetString(row, "algorithm"),
				SignedAt:   amGetString(row, "signed_at"),
				EventCount: eventCount,
			}
			ok = true
		}
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "batch not found")
		return
	}

	rec := v.(*IntegritySignature)

	sig, err := base64.StdEncoding.DecodeString(rec.Signature)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "invalid signature encoding")
		return
	}

	valid := ed25519.Verify(classicPub, []byte(batchData), sig)
	writeJSON(w, http.StatusOK, map[string]any{
		"batch_id":  batchID,
		"valid":     valid,
		"algorithm": rec.Algorithm,
		"signed_at": rec.SignedAt,
	})
}
