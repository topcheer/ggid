package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

// dpopCache is a read-through cache for DPoP binding lookups (hot path).
// Persisted to PG via mapRepoVar for durability.
var dpopCache sync.Map // token → jkt

// BindTokenToDPoP associates an access token with a DPoP key thumbprint.
// Persists to PG and caches in memory for fast lookups.
// (#175 R70) Kept only for compatibility: bindings are now write-once -
// use TryBindTokenToDPoP which refuses to re-bind a token already bound
// to a DIFFERENT key (re-binding defeated RFC 9449 sender-constraining:
// a thief could point a stolen token at their own key).
func BindTokenToDPoP(token, jkt string) {
	TryBindTokenToDPoP(token, jkt)
}

// dpopCacheCap mirrors the stateStore cap (grant_authorization_code.go):
// each entry is small but an attacker-controlled token flood must not
// grow the cache without bound.
const dpopCacheCap = 100000

// (#229 R91) roominess check ONLY - the LoadOrStore in TryBindTokenToDPoP
// must be the sole cache writer: this helper's unconditional Store let a
// racing goroutine pre-clobber the entry so its own LoadOrStore passed
// vacuously and the LAST writer won, defeating the #175 R70 write-once.
func dpopCacheRoomy() bool {
	n := 0
	dpopCache.Range(func(_, _ any) bool { n++; return n < dpopCacheCap+1 })
	return n < dpopCacheCap
}

// TryBindTokenToDPoP binds token->jkt WRITE-ONCE. Returns false when the
// token is already bound to a different key (re-bind attempt) or the
// cache is full. Idempotent when jkt matches the existing binding.
func TryBindTokenToDPoP(token, jkt string) bool {
	// (#175 R70) consult the full read path first: a restart may have
	// emptied dpopCache while PG still holds the binding.
	// (#225 R89) a PG read ERROR must refuse the bind, not degrade the
	// write-once guard to best-effort: the error-blind read let a re-bind
	// to an attacker key pass precisely while the DB was flaky.
	existing, readErr := checkTokenDPoPBindingE(token)
	if readErr != nil {
		return false
	}
	if existing != "" {
		return existing == jkt
	}
	if !dpopCacheRoomy() {
		return false
	}
	// LoadOrStore closes the concurrent-race window: if another goroutine
	// bound a different jkt in between, the loser sees it here and bails
	// WITHOUT persisting - the cache winner owns the PG write too.
	// (#229 R91) it is the ONLY cache writer on this path.
	if actual, loaded := dpopCache.LoadOrStore(token, jkt); loaded && actual != jkt {
		if s, ok := actual.(string); !ok || s != jkt {
			return false
		}
	}
	if mapRepoVar != nil {
		mapRepoVar.Store(nil, "oauth_dpop_bindings", token, map[string]any{"jkt": jkt})
	}
	return true
}

// CheckTokenDPoPBinding returns the bound JKT for a token (empty = not
// bound). Kept for compatibility with existing callers; security-critical
// paths use checkTokenDPoPBindingE so a PG error is distinguishable from a
// genuine miss (#225 R89).
func CheckTokenDPoPBinding(token string) string {
	jkt, _ := checkTokenDPoPBindingE(token)
	return jkt
}

// checkTokenDPoPBindingE is the error-surfacing form: a non-nil error means
// the persistence layer could not answer (infra failure), which callers
// must treat as "unknown", never as "not bound".
func checkTokenDPoPBindingE(token string) (string, error) {
	if v, ok := dpopCache.Load(token); ok {
		return v.(string), nil
	}
	// Cache miss — try PG.
	if mapRepoVar != nil {
		row, err := mapRepoVar.Get(nil, "oauth_dpop_bindings", token)
		if err != nil {
			if errors.Is(err, errMapNotFound) {
				return "", nil // genuine miss
			}
			return "", err
		}
		if row != nil {
			jkt := omGetString(row, "jkt")
			if jkt != "" {
				dpopCache.Store(token, jkt)
				return jkt, nil
			}
		}
	}
	return "", nil
}

// --- (#225 R89) DPoP proof replay protection (RFC 9449 jti uniqueness) ---
//
// A captured proof JWT used to stay valid for its full 5-minute freshness
// window because nothing recorded seen jtis. dpopJTIOnce enforces one-time
// use per proof within the window. In-memory on purpose: the DPoP
// enforcement surface today is these two handlers only (no first-party
// consumers); when proof validation moves onto the token-issuance path it
// must graduate to the shared Redis store (SET NX EX 300, fail closed on
// Redis error per the #216 precedent) for cross-instance uniqueness.
var dpopJTISeen sync.Map // jti -> expiry (time.Time)

const dpopJTIWindow = 5 * time.Minute

// dpopJTIOnce reports whether this jti is fresh (first use). Duplicate use
// within the window is a replay and returns false. Store growth is bounded
// the same way as dpopCache.
func dpopJTIOnce(jti string) bool {
	if jti == "" {
		return true // nothing to enforce; validation elsewhere rejects empty
	}
	now := time.Now()
	if v, ok := dpopJTISeen.Load(jti); ok {
		if exp, ok := v.(time.Time); ok && now.Before(exp) {
			return false // replay
		}
	}
	n := 0
	dpopJTISeen.Range(func(_, _ any) bool { n++; return n < dpopCacheCap+1 })
	if n >= dpopCacheCap {
		// Cap reached: purge expired entries to make room. The
		// LoadOrStore below still enforces single-use for live jtis even
		// if the map stays near the cap (expired entries are lazily
		// reclaimed on the next sweep).
		dpopJTISeen.Range(func(k, v any) bool {
			if exp, ok := v.(time.Time); ok && !now.Before(exp) {
				dpopJTISeen.Delete(k)
			}
			return true
		})
	}
	if actual, loaded := dpopJTISeen.LoadOrStore(jti, now.Add(dpopJTIWindow)); loaded {
		if exp, ok := actual.(time.Time); ok && now.Before(exp) {
			return false
		}
	}
	return true
}

// POST /api/v1/oauth/token/dpop-bind — bind an access token to a DPoP key.
func handleDPoPTokenBind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	// P0-2 Security: Require Bearer auth — only token holder can bind DPoP.
	bearerToken := ""
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		bearerToken = strings.TrimPrefix(auth, "Bearer ")
	}
	if bearerToken == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authorization Bearer token required"})
		return
	}
	var req struct {
		AccessToken string `json:"access_token"`
		DPoPProof   string `json:"dpop_proof"`
		DPoPJKT     string `json:"dpop_jkt"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	if req.AccessToken == "" {
		req.AccessToken = bearerToken
	}
	if req.AccessToken != bearerToken {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_token must match authenticated bearer token"})
		return
	}
	jkt := req.DPoPJKT
	if jkt == "" && req.DPoPProof != "" {
		// (#186 R73) parse against the REAL request URI - the hardcoded
		// "https://example.com/token" made the htm/htu check vacuous here.
		bindURI := r.URL.Path
		if r.Host != "" {
			scheme := "https"
			if r.TLS == nil {
				scheme = "http"
			}
			bindURI = scheme + "://" + r.Host + r.URL.Path
		}
		proof, err := service.ValidateDPoPProofForToken(req.DPoPProof, r.Method, bindURI, "")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid DPoP proof"})
			return
		}
		// (#225 R89) RFC 9449: a proof is single-use within its window.
		if !dpopJTIOnce(proof.JTI) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "DPoP proof replayed (jti already used)"})
			return
		}
		jkt = computeKeyThumbprint(proof.PublicKey)
	}
	if jkt == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "dpop_jkt or dpop_proof is required"})
		return
	}
	// (#225 R89) a binding-store read error must answer 503, not a 409
	// "already bound" misdiagnosis (sa-78 completeness finding).
	if _, bindErr := checkTokenDPoPBindingE(req.AccessToken); bindErr != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "binding store unavailable"})
		return
	}
	if !TryBindTokenToDPoP(req.AccessToken, jkt) { // (#175 R70) write-once: an already-bound token cannot be pointed at a different key
		writeJSON(w, http.StatusConflict, map[string]any{"error": "token already bound to a different DPoP key"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "bound", "token_prefix": req.AccessToken[:8] + "...",
		"jkt": jkt, "bound_at": time.Now().UTC().Format(time.RFC3339),
	})
}

// POST /api/v1/oauth/token/dpop-verify — verify that a token matches the DPoP key.
func handleDPoPTokenVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		AccessToken string `json:"access_token"`
		DPoPProof   string `json:"dpop_proof"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	if req.AccessToken == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "access_token is required"})
		return
	}
	boundJKT, bindErr := checkTokenDPoPBindingE(req.AccessToken)
	if bindErr != nil {
		// (#225 R89) infra error must not be answered as is_bound:false -
		// that turned an outage into a sender-constraining bypass oracle.
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"is_bound": false, "valid": false, "error": "binding store unavailable"})
		return
	}
	if boundJKT == "" {
		writeJSON(w, http.StatusOK, map[string]any{"is_bound": false, "valid": true})
		return
	}
	if req.DPoPProof == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"is_bound": true, "valid": false, "error": "token is DPoP-bound but no DPoP proof provided"})
		return
	}
	// (#186 R73) the proof used to be parsed against a hardcoded fake htu
	// ("https://example.com/token") making htm/htu binding vacuous, and ath
	// was never checked - the endpoint was a binding oracle answering
	// is_bound+jkt for arbitrary tokens. Validate against the real request
	// URI and require ath == hash(access_token).
	verifyURI := r.URL.Path
	if r.Host != "" {
		scheme := "https"
		if r.TLS == nil {
			scheme = "http"
		}
		verifyURI = scheme + "://" + r.Host + r.URL.Path
	}
	proof, err := service.ValidateDPoPProofForToken(req.DPoPProof, r.Method, verifyURI, req.AccessToken)
	if err != nil {
		// (#522 T6 R306) fixed message - jose library parse/validation internals
		// were echoed to the client (forgery-debugging aid).
		writeJSON(w, http.StatusUnauthorized, map[string]any{"is_bound": true, "valid": false, "error": "invalid DPoP proof"})
		return
	}
	// (#225 R89) single-use proof within the freshness window.
	if !dpopJTIOnce(proof.JTI) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"is_bound": true, "valid": false, "error": "DPoP proof replayed (jti already used)"})
		return
	}
	actualJKT := computeKeyThumbprint(proof.PublicKey)
	if actualJKT != boundJKT {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"is_bound": true, "valid": false, "error": "DPoP key thumbprint mismatch"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"is_bound": true, "valid": true, "jkt": boundJKT})
}
