// Package middleware provides shared HTTP middleware for GGID services.
package middleware

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	// InternalAuthHeaderService is the header carrying the calling service name.
	InternalAuthHeaderService = "X-Internal-Service"
	// InternalAuthHeaderTimestamp is the Unix timestamp for replay prevention.
	InternalAuthHeaderTimestamp = "X-Internal-Timestamp"
	// InternalAuthHeaderSignature is the HMAC-SHA256 signature.
	InternalAuthHeaderSignature = "X-Internal-Signature"
	// InternalAuthHeaderSignatureV2 is the body-bound HMAC-SHA256 signature
	// (R47 strict binding; only verified when StrictBodyBinding is set).
	InternalAuthHeaderSignatureV2 = "X-Internal-Signature-V2"
	// InternalAuthHeaderBodyDigest carries the SHA-256 hex digest of the
	// request body that the V2 signature binds.
	InternalAuthHeaderBodyDigest = "X-Internal-Body-Digest"

	// defaultReplayWindow is the max time skew allowed (seconds).
	defaultReplayWindow = 120

	// strictBodyCap bounds body buffering for digest computation on both the
	// sign and verify sides; internal service-to-service JSON stays far below.
	strictBodyCap = 10 << 20
)

// InternalAuthConfig configures the internal auth middleware.
type InternalAuthConfig struct {
	Secret       []byte
	PrevSecret   []byte   // optional, for key rotation
	ReplayWindow int64    // seconds; defaults to 120
	Whitelist    []string // paths that skip internal auth
	// StrictBodyBinding (R47) additionally requires the X-Internal-Signature-V2
	// + X-Internal-Body-Digest pair and verifies the V2 signature over the
	// v1 domain PLUS the body digest. This closes the same-path body-swap
	// replay inside the 120s window (R45 sa-54 P2). Opt-in because rolling it
	// out requires every signer to call SignInternalRequestStrict first;
	// SignInternalRequestStrict emits BOTH signatures so mixed fleets verify
	// during the rollout (legacy verifiers use V1, strict ones require V2).
	StrictBodyBinding bool
}

// LoadInternalSecret loads the internal auth secret from env vars.
// SECURITY: fail-closed unless GGID_ENV is explicitly "test" or "dev".
// Any other value (prod/production/live/staging/empty) requires explicit secret.
func LoadInternalSecret() []byte {
	secret := os.Getenv("GGID_INTERNAL_SECRET")
	if secret == "" {
		env := os.Getenv("GGID_ENV")
		if env != "test" && env != "dev" {
			log.Fatal("GGID_INTERNAL_SECRET must be set when GGID_ENV is not 'test' or 'dev'")
		}
		secret = "dev-internal-secret"
		log.Println("WARNING: using default internal secret — not for production")
	} else if len(secret) < 16 || isWeakSecret(secret) {
		env := os.Getenv("GGID_ENV")
		if env != "test" && env != "dev" {
			log.Fatal("GGID_INTERNAL_SECRET is too weak (min 16 chars, no common values like 'changeme', 'secret')")
		}
		log.Println("WARNING: GGID_INTERNAL_SECRET is weak — not for production")
	}
	return []byte(secret)
}

// isWeakSecret checks against common weak values.
func isWeakSecret(s string) bool {
	weak := []string{"changeme", "secret", "password", "ggid", "internal", "default"}
	lower := strings.ToLower(s)
	for _, w := range weak {
		if lower == w {
			return true
		}
	}
	return false
}

// LoadInternalSecrets loads current + previous secrets for rotation.
func LoadInternalSecrets() (current, prev []byte) {
	current = LoadInternalSecret()
	if s := os.Getenv("GGID_INTERNAL_SECRET_PREV"); s != "" {
		prev = []byte(s)
	}
	return current, prev
}

// InternalAuth returns middleware that validates HMAC-signed internal headers.
func InternalAuth(cfg InternalAuthConfig) func(http.Handler) http.Handler {
	if cfg.ReplayWindow <= 0 {
		cfg.ReplayWindow = defaultReplayWindow
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check whitelist.
			for _, path := range cfg.Whitelist {
				if WhitelistMatch(r.URL.Path, path) {
					next.ServeHTTP(w, r)
					return
				}
			}

			// If no secret configured, allow (dev mode without InternalAuth).
			// (#233 R482) production-family envs fail closed instead.
			if len(cfg.Secret) == 0 {
				if internalAuthFailClosedEnv() {
					deny(w, r, "internal auth not configured")
					return
				}
				warnEmptyInternalAuthSecret("InternalAuth")
				next.ServeHTTP(w, r)
				return
			}

			service := r.Header.Get(InternalAuthHeaderService)
			tsStr := r.Header.Get(InternalAuthHeaderTimestamp)
			sigHex := r.Header.Get(InternalAuthHeaderSignature)

			if service == "" || tsStr == "" || sigHex == "" {
				deny(w, r, "missing internal auth headers")
				return
			}

			// SECURITY (#170 R68): the gateway Director used to sign EVERY
			// proxied client request as service "gateway", so an HMAC that
			// passes this middleware could arrive on ordinary relayed
			// tenant traffic - audit's internal-only usage ingest (billing
			// source) was then reachable by any tenant:admin. Relayed traffic
			// no longer carries a signature at all; the metering flusher signs
			// as "gateway-metering". Any ingress claiming the relay identity is
			// rejected outright.
			if service == "gateway" {
				deny(w, r, "reserved internal service identity")
				return
			}
			// (#233 R93) gateway-relay is the identity the gateway signs
			// RELAYED tenant traffic with (RelayAuthPathOnly below). It may
			// never satisfy an InternalAuth gate: that would recreate the
			// #170 confused deputy in the other direction.
			if service == RelayServiceName {
				deny(w, r, "reserved relay identity")
				return
			}

			ts, err := strconv.ParseInt(tsStr, 10, 64)
			if err != nil {
				deny(w, r, "invalid timestamp")
				return
			}

			now := time.Now().Unix()
			if math.Abs(float64(now-ts)) > float64(cfg.ReplayWindow) {
				deny(w, r, "timestamp outside replay window")
				return
			}

			// Request ID used in signature (reuse X-Request-ID).
			reqID := r.Header.Get("X-Request-ID")
			// Bind signature to method + path to prevent replay against
			// different endpoints within the replay window; (#337 R149
			// hardening) the identity headers are bound too so a captured
			// signature cannot be replayed with a swapped X-User-ID.
			payload := relayPayloadFromReq(service, tsStr, reqID, r)

			// (#R47) strict body binding: within the replay window a captured
			// V1 signature could be replayed against the SAME method+path with
			// a DIFFERENT body. Strict mode requires the V2 signature whose
			// domain includes the SHA-256 digest of the received body, so any
			// body swap (or digest-header forgery) fails verification.
			if cfg.StrictBodyBinding {
				if !verifyStrictBodyBinding(w, r, cfg, payload) {
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			// Try current secret, then prev.
			if !verifyHMAC(cfg.Secret, payload, sigHex) {
				// Current secret failed — try prev if available.
				prevOK := len(cfg.PrevSecret) > 0 && verifyHMAC(cfg.PrevSecret, payload, sigHex)
				if !prevOK {
					deny(w, r, "invalid signature")
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

// SignInternalRequest injects HMAC signature headers into an outbound request.
// Used by services that call other services directly (e.g., auth→identity).
func SignInternalRequest(req *http.Request, serviceName string, secret []byte) {
	if len(secret) == 0 || req == nil {
		return
	}
	ts := time.Now().Unix()
	tsStr := strconv.FormatInt(ts, 10)
	// (R64 sa-129 P0 fix) Mint-and-Set an empty X-Request-ID BEFORE
	// signing: receiver-side RequestID middleware now propagates a minted id
	// inward via the header, so a sender that signs reqID="" while sending
	// no header gets its signature torn apart by the receiver's minted id
	// (HMAC mismatch -> 403). Minting here makes the signed id the id on the
	// wire, and the receiver's outer RequestID round-trips it unchanged.
	reqID := req.Header.Get("X-Request-ID")
	if reqID == "" {
		reqID = uuid.New().String()
		req.Header.Set("X-Request-ID", reqID)
	}
	payload := relayPayloadFromReq(serviceName, tsStr, reqID, req)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))

	req.Header.Set(InternalAuthHeaderService, serviceName)
	req.Header.Set(InternalAuthHeaderTimestamp, tsStr)
	req.Header.Set(InternalAuthHeaderSignature, sig)
}

// relayPayload (#337 R149 hardening sa-314; #348 R163 authorization headers)
// builds the signed payload. Binding the identity headers into the HMAC
// closes the captured-signature same-path identity swap; #348 extends the
// binding to the AUTHORIZATION headers (X-Scopes/X-User-Role/X-Is-Admin/
// X-User-Scopes) because identity makes every admin-gate decision off
// X-Scopes - a captured signature replayed with X-Scopes: platform:admin
// must not verify either. Requests without these headers (pure
// service-to-service calls) sign empty strings uniformly on both sides.
func relayPayload(service, tsStr, reqID, method, path, userID, tenantID, scopes, userRole, isAdmin, userScopes string) string {
	return strings.Join([]string{service, tsStr, reqID, method, path, userID, tenantID, scopes, userRole, isAdmin, userScopes}, "|")
}

// relayPayloadFromReq derives the signed payload straight from the request
// so sign (SignInternalRequest) and verify (RelayAuthPathOnly,
// relaySignatureValid) stay byte-identical (#348): one builder, no drift.
func relayPayloadFromReq(service, tsStr, reqID string, r *http.Request) string {
	return relayPayload(service, tsStr, reqID, r.Method, r.URL.Path,
		r.Header.Get("X-User-ID"), r.Header.Get("X-Tenant-ID"),
		r.Header.Get("X-Scopes"), r.Header.Get("X-User-Role"),
		r.Header.Get("X-Is-Admin"), r.Header.Get("X-User-Scopes"))
}

// ComputeSignature computes the HMAC-SHA256 signature for the given inputs.
func ComputeSignature(secret []byte, service, tsStr, reqID string) string {
	payload := service + "|" + tsStr + "|" + reqID
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// ComputeSignatureBound computes the HMAC-SHA256 signature including method
// and path to prevent cross-endpoint replay.
func ComputeSignatureBound(secret []byte, service, tsStr, reqID, method, path string) string {
	payload := service + "|" + tsStr + "|" + reqID + "|" + method + "|" + path
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyHMAC(secret []byte, payload, sigHex string) bool {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	expected := mac.Sum(nil)
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	return hmac.Equal(expected, got)
}

func deny(w http.ResponseWriter, r *http.Request, reason string) {
	log.Printf("internal auth denied: %s remote=%s path=%s", reason, r.RemoteAddr, r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"error":"internal auth failed"}`))
}

// DefaultWhitelist returns standard paths that skip internal auth.
func DefaultWhitelist() []string {
	return []string{
		"/healthz",
		"/metrics",
		"/readyz",
	}
}

// InternalAuthPaths applies full InternalAuth to the exact given paths in
// addition to the /internal/ prefix rule (#142 R58): service routes that
// live on public prefixes (e.g. audit's /api/v1/audit/usage ingest, which
// is written by the gateway metering flusher) must not rely on the
// gateway being the only ingress.
func InternalAuthPaths(cfg InternalAuthConfig, paths ...string) func(http.Handler) http.Handler {
	if len(cfg.Secret) == 0 && internalAuthFailClosedEnv() {
		// (#233 R482) production-family env with no secret: deny everything
		// rather than warn-and-pass-through.
		log.Printf("ERROR: InternalAuthPaths misconfigured: empty internal secret under GGID_ENV=%q - failing closed", os.Getenv("GGID_ENV"))
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deny(w, r, "internal auth not configured")
			})
		}
	}
	if len(cfg.Secret) == 0 {
		warnEmptyInternalAuthSecret("InternalAuthPaths")
		return func(next http.Handler) http.Handler { return next }
	}
	authMW := InternalAuth(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, p := range paths {
				if r.URL.Path == p {
					authMW(next).ServeHTTP(w, r)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// InternalAuthPathOnly applies InternalAuth only to paths containing "/internal/".
// All other paths (public APIs, healthz, metrics) pass without any auth check.
// warnEmptyInternalAuthSecret makes the empty-secret fail-open path loud
// instead of silent (#545 R314): the dev-allow semantics stay (tests pin
// them, internal_auth_test.go Secret:nil), but a production misconfiguration
// now leaves a single visible WARNING in the log - mirroring the dev-secret
// WARNING above. One line per process, whichever site trips first.
// internalAuthFailClosedEnv reports whether the running environment must
// fail closed when no internal secret is configured. Explicit production-
// family GGID_ENV values (prod/production/live/staging) deny instead of the
// historical warn-and-pass-through; dev/test/empty keep the legacy
// pass-through so local runs and unit tests that build handlers without a
// secret keep working (#233 R482 constructor-level hardening - the
// LoadInternalSecret loader already log.Fatal's these envs, this closes
// the direct-construction bypass).
func internalAuthFailClosedEnv() bool {
	switch os.Getenv("GGID_ENV") {
	case "prod", "production", "live", "staging":
		return true
	default:
		return false
	}
}

// warnEmptyInternalAuthSecret logs (once) that a site is running without
// internal auth. In fail-closed environments callers deny instead.
var warnEmptyInternalAuthSecretOnce sync.Once

func warnEmptyInternalAuthSecret(site string) {
	warnEmptyInternalAuthSecretOnce.Do(func() {
		log.Printf("WARNING: %s running WITHOUT internal auth (empty GGID_INTERNAL_SECRET) - requests are unauthenticated", site)
	})
}

func InternalAuthPathOnly(cfg InternalAuthConfig) func(http.Handler) http.Handler {
	if len(cfg.Secret) == 0 && internalAuthFailClosedEnv() {
		// (#233 R482) production-family env with no secret: deny everything
		// rather than warn-and-pass-through (direct-construction bypass of
		// the LoadInternalSecret loader guard).
		log.Printf("ERROR: InternalAuthPathOnly misconfigured: empty internal secret under GGID_ENV=%q - failing closed", os.Getenv("GGID_ENV"))
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deny(w, r, "internal auth not configured")
			})
		}
	}
	if len(cfg.Secret) == 0 {
		warnEmptyInternalAuthSecret("InternalAuthPathOnly")
		return func(next http.Handler) http.Handler { return next }
	}
	authMW := InternalAuth(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/internal/") {
				next.ServeHTTP(w, r)
				return
			}
			authMW(next).ServeHTTP(w, r)
		})
	}
}

// RelayServiceName is the internal identity the gateway signs every relayed
// (proxied) request with (#233 R93). It is reserved: InternalAuth rejects it,
// and only RelayAuthPathOnly accepts it.
const RelayServiceName = "gateway-relay"

// RelayAuthPathOnly gates NON-/internal/ paths with the relay signature: the
// request must carry a valid HMAC for identity RelayServiceName, bound to its
// method+path (#233 R93). /internal/ paths pass through untouched (they stay
// under InternalAuthPathOnly with service-specific identities). When no
// secret is configured it is a no-op (dev mode), matching InternalAuthPathOnly.
// trustedIdentityHeaders (#337) are the gateway-injected identity headers:
// they must never be honored on an unauthenticated (whitelisted) path.
var trustedIdentityHeaders = []string{
	"X-User-ID", "X-Tenant-ID", "X-Scopes", "X-User-Role", "X-Is-Admin", "X-User-Scopes",
}

// relayAllowedServices (#349 R163) is the deliberate set of service
// identities the relay gate accepts. gateway-relay is the proxy director;
// auth-service signs its direct identity calls via SignInternalRequest.
// Anyone in this set still needs the shared GGID_INTERNAL_SECRET HMAC.
var relayAllowedServices = map[string]bool{
	RelayServiceName: true,
	"auth-service":   true,
}

// WhitelistMatch reports whether request path p matches a whitelist
// entry. Entries NOT ending in '/' are EXACT matches only; entries
// ending in '/' are prefix matches. (R185 sa-119/sa-121) the old bare
// strings.HasPrefix over-matched: whitelist entry
// "/api/v1/tenants/resolve" also skipped the relay HMAC gate for
// "/resolveX" AND "/resolve/<sub>". Latent-only today (downstream
// fail-closed), but the first future non-UUID-keyed handler under the
// prefix would become silently unauthenticated.
//
// (#888 R29) exported so header-strip layers consume the SAME rule as
// the relay gate: identity's strip twin kept a bare strings.HasPrefix
// copy and over-stripped gateway-injected identity headers on future
// whitelist-sibling paths (e.g. /api/v1/tenants/resolve-stats),
// fail-closing those routes.
func WhitelistMatch(p, entry string) bool {
	if p == entry {
		return true
	}
	return strings.HasSuffix(entry, "/") && strings.HasPrefix(p, entry)
}

func RelayAuthPathOnly(cfg InternalAuthConfig) func(http.Handler) http.Handler {
	if len(cfg.Secret) == 0 {
		cfg.Secret = LoadInternalSecret()
	}
	if len(cfg.Secret) == 0 {
		warnEmptyInternalAuthSecret("RelayAuthPathOnly")
		return func(next http.Handler) http.Handler { return next }
	}
	if cfg.ReplayWindow <= 0 {
		cfg.ReplayWindow = defaultReplayWindow
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, path := range cfg.Whitelist {
				if WhitelistMatch(r.URL.Path, path) {
					// (#337 R148, revised R149) whitelisted paths are
					// unauthenticated pass-throughs (health, /oauth/
					// protocol endpoints, .well-known) - a caller reaching
					// the service directly or via a non-gateway proxy (the
					// envoy template routes /oauth without JWT authn) must
					// not be able to forge the gateway-injected identity
					// headers. The gateway signs EVERY relayed request
					// (router.go #233) including /oauth/* client traffic
					// it fronts, so: a VALID relay signature proves the
					// request transited the gateway with its JWT-verified
					// identity headers re-derived there - keep them (the
					// consent approve path is header-only); an absent or
					// invalid signature strips them unconditionally.
					if !relaySignatureValid(cfg, r) {
						for _, h := range trustedIdentityHeaders {
							r.Header.Del(h)
						}
					}
					next.ServeHTTP(w, r)
					return
				}
			}
			if strings.Contains(r.URL.Path, "/internal/") {
				next.ServeHTTP(w, r)
				return
			}
			service := r.Header.Get(InternalAuthHeaderService)
			tsStr := r.Header.Get(InternalAuthHeaderTimestamp)
			sigHex := r.Header.Get(InternalAuthHeaderSignature)
			// (#349 R163) the gate accepts the gateway relay identity plus
			// explicitly permitted direct service callers (auth-service,
			// which calls identity directly instead of transiting the
			// gateway). The shared HMAC secret is the real gate; the
			// service name is attribution, so the allowed set stays small
			// and deliberate.
			if !relayAllowedServices[service] || tsStr == "" || sigHex == "" {
				deny(w, r, "missing relay auth headers")
				return
			}
			ts, err := strconv.ParseInt(tsStr, 10, 64)
			if err != nil {
				deny(w, r, "invalid timestamp")
				return
			}
			now := time.Now().Unix()
			if now-ts > cfg.ReplayWindow || ts-now > cfg.ReplayWindow {
				deny(w, r, "timestamp outside replay window")
				return
			}
			reqID := r.Header.Get("X-Request-ID")
			payload := relayPayloadFromReq(service, tsStr, reqID, r)
			if !verifyHMAC(cfg.Secret, payload, sigHex) {
				if len(cfg.PrevSecret) > 0 && verifyHMAC(cfg.PrevSecret, payload, sigHex) {
					next.ServeHTTP(w, r)
					return
				}
				deny(w, r, "invalid relay signature")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SignRelayRequest signs an outbound RELAYED request with the reserved relay
// identity (#233 R93) - used by the gateway proxy director.
// relaySignatureValid (#337 R149) reports whether the request carries a
// valid, fresh, method+path-bound relay HMAC - i.e. it provably transited
// the gateway, which re-derives the identity headers there.
func relaySignatureValid(cfg InternalAuthConfig, r *http.Request) bool {
	service := r.Header.Get(InternalAuthHeaderService)
	tsStr := r.Header.Get(InternalAuthHeaderTimestamp)
	sigHex := r.Header.Get(InternalAuthHeaderSignature)
	if !relayAllowedServices[service] || tsStr == "" || sigHex == "" {
		return false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return false
	}
	now := time.Now().Unix()
	if now-ts > cfg.ReplayWindow || ts-now > cfg.ReplayWindow {
		return false
	}
	reqID := r.Header.Get("X-Request-ID")
	payload := relayPayloadFromReq(service, tsStr, reqID, r)
	if verifyHMAC(cfg.Secret, payload, sigHex) {
		return true
	}
	return len(cfg.PrevSecret) > 0 && verifyHMAC(cfg.PrevSecret, payload, sigHex)
}

func SignRelayRequest(req *http.Request, secret []byte) {
	SignInternalRequest(req, RelayServiceName, secret)
}

// SignInternalRequestStrict signs an outbound internal request with BOTH the
// legacy V1 signature (method+path+identity headers) and the V2 body-bound
// signature (V1 domain + SHA-256 body digest). Legacy verifiers keep working
// from V1 during a mixed-version rollout; verifiers with StrictBodyBinding
// require the V2 pair. Bodies larger than strictBodyCap fall back to V1-only
// with a warning (streaming uploads should not go through internal JSON
// endpoints anyway).
func SignInternalRequestStrict(req *http.Request, serviceName string, secret []byte) {
	if len(secret) == 0 || req == nil {
		return
	}
	// Buffer the body first (restored below) so the digest covers the exact
	// bytes the verifier will re-read.
	var body []byte
	if req.Body != nil {
		buf, err := io.ReadAll(io.LimitReader(req.Body, strictBodyCap+1))
		if err != nil || len(buf) > strictBodyCap {
			log.Printf("WARNING: SignInternalRequestStrict: body unavailable or over cap (%d) - signing V1 only for %s %s", strictBodyCap, req.Method, req.URL.Path)
			req.Body = io.NopCloser(bytes.NewReader(buf))
			SignInternalRequest(req, serviceName, secret)
			return
		}
		body = buf
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	SignInternalRequest(req, serviceName, secret) // sets service/ts/V1 headers
	tsStr := req.Header.Get(InternalAuthHeaderTimestamp)
	reqID := req.Header.Get("X-Request-ID")
	digest := hex.EncodeToString(sha256Sum(body))
	payloadV2 := relayPayloadFromReq(serviceName, tsStr, reqID, req) + "|" + digest
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payloadV2))
	req.Header.Set(InternalAuthHeaderBodyDigest, digest)
	req.Header.Set(InternalAuthHeaderSignatureV2, hex.EncodeToString(mac.Sum(nil)))
}

// verifyStrictBodyBinding enforces the V2 signature pair: the digest header
// must match the received body (constant-time) and the V2 HMAC over the v1
// payload + digest must verify against the current or previous secret. The
// body is fully restored for the downstream handler.
func verifyStrictBodyBinding(w http.ResponseWriter, r *http.Request, cfg InternalAuthConfig, payloadV1 string) bool {
	sigV2 := r.Header.Get(InternalAuthHeaderSignatureV2)
	digestHdr := r.Header.Get(InternalAuthHeaderBodyDigest)
	if sigV2 == "" || digestHdr == "" {
		deny(w, r, "strict body binding requires V2 signature headers")
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, strictBodyCap+1))
	if err != nil || len(body) > strictBodyCap {
		deny(w, r, "body unavailable or over cap for strict binding")
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	digest := hex.EncodeToString(sha256Sum(body))
	// Constant-time compare over the equal-length hex encodings (both 64
	// bytes); mixing hex-string bytes with raw decoded bytes never matched.
	if !hmac.Equal([]byte(digest), []byte(digestHdr)) {
		deny(w, r, "body digest mismatch")
		return false
	}
	payloadV2 := payloadV1 + "|" + digestHdr
	if !verifyHMAC(cfg.Secret, payloadV2, sigV2) {
		if !(len(cfg.PrevSecret) > 0 && verifyHMAC(cfg.PrevSecret, payloadV2, sigV2)) {
			deny(w, r, "invalid V2 signature")
			return false
		}
	}
	return true
}

// sha256Sum is a tiny helper so hex encoding of the array-sum works.
func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}
