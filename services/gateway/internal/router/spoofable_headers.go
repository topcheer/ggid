package router

import "net/http"

// (#861 R61) Single source of truth for client-spoofable identity headers.
//
// History: the main director (router.go) and the ZTNA protected-app proxy
// (protected_app_router.go) each carried their own hand-rolled strip lists;
// the ZTNA list was missing 6 headers the director strips with SECURITY
// comments (X-Impersonated, X-Tenant-Verified, X-User-Scopes, X-User-Name,
// X-Tier, X-API-Key), so client-forged values reached third-party upstreams
// that trust GGID headers (the InjectHeaders feature's stated premise).
//
// Both legs now strip this shared set. Headers the gateway legitimately
// RE-DERIVES from verified context (X-Scopes, X-User-Role, X-Is-Admin,
// X-Tenant-ID, X-Real-IP) are stripped here and re-injected afterwards by
// each leg's own derivation step - strip-then-rederive, never passthrough.
//
// Deliberately NOT in this list:
//   - X-Real-IP / X-Forwarded-For / X-Forwarded-Host / X-Forwarded-Proto:
//     the director captures the vouched client IP from them BEFORE stripping
//     (#394 R202 ordering), so they stay in the director's ordered inline
//     chain rather than a shared unconditional list.
//   - X-Device-Trusted / X-Device-ID / X-Device-JWT-ID: ZTNA strips them,
//     but the director may forward gateway-derived device context, so they
//     remain local to protected_app_router.go.
var spoofableIdentityHeaders = []string{
	"X-User-Name",
	"X-Scopes",
	"X-User-Role",
	"X-User-Roles",
	"X-User-Scopes",
	"X-Is-Admin",
	"X-Step-Up-Token",
	"X-Impersonated",
	"X-Tenant-Verified",
	"X-Tenant-ID",
	"X-Tier",
	"X-API-Key",
	// (#898 R33) never injected by the gateway (it signs
	// X-Internal-Signature instead); strip client-supplied values so a
	// dead header cannot masquerade as gateway attestation downstream.
	"X-Internal-Secret",
}

// stripSpoofableIdentityHeaders removes every client-supplied identity
// header in the shared list. Call it BEFORE any derivation/injection step
// so re-injected values come only from verified context.
func stripSpoofableIdentityHeaders(h http.Header) {
	h.Del("X-User-Name")
	h.Del("X-Scopes")
	h.Del("X-User-Role")
	h.Del("X-User-Roles")
	h.Del("X-User-Scopes")
	h.Del("X-Is-Admin")
	h.Del("X-Step-Up-Token")
	h.Del("X-Impersonated")
	h.Del("X-Tenant-Verified")
	h.Del("X-Tenant-ID")
	h.Del("X-Tier")
	h.Del("X-API-Key")
	h.Del("X-Internal-Secret") // (#898 R33) dead credential header
}
