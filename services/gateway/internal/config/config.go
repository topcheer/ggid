// Package config defines the API Gateway configuration.
package config

import (
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

// RouteTimeout holds per-route timeout configuration.
// Zero-value fields fall back to the global defaults.
type RouteTimeout struct {
	Read  time.Duration `yaml:"read"`  // time to read the response headers from backend
	Write time.Duration `yaml:"write"` // time to write the full request to backend
	Idle  time.Duration `yaml:"idle"`  // idle timeout for keepalive connections
	Dial  time.Duration `yaml:"dial"`  // dial timeout
}

// RouteConfig holds metadata for a single route.
type RouteConfig struct {
	URL     string       `yaml:"url"`
	Timeout RouteTimeout `yaml:"timeout"`
}

// Config is the root configuration for the API Gateway.
type Config struct {
	Addr          string            `yaml:"addr"`
	DomainSuffix  string            `yaml:"domain_suffix"`
	JWKSURL       string            `yaml:"jwks_url"`
	JWTIssuer     string            `yaml:"jwt_issuer"`
	JWTAudience   string            `yaml:"jwt_audience"`
	PublicKeyPath string            `yaml:"public_key_path"`
	DatabaseURL   string            `yaml:"database_url"`
	Routes        map[string]string `yaml:"routes"` // path_prefix -> backend URL (backward compat)
	// (#394 R202) reverse-proxy peers (nginx/envoy CIDRs) whose
	// X-Real-IP we may trust after stripping client-supplied copies.
	// Empty = trust nobody: the gateway re-injects only the honest peer IP.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// MetricsExpose switches the /metrics handler on. Off by default (external
	// pentest 2026-12 S2-5 retest): a public ingress that SNATs the client
	// before the gateway makes forwarded public requests look like in-cluster
	// callers, so exposure must be an explicit operator decision.
	MetricsExpose bool `yaml:"metrics_expose"`
	// DeepHealthExpose switches the detailed health bodies (/healthz/deep, and
	// the per-service detail of /healthz/ready) on. Off by default (external
	// pentest 2026-12 S2-6): they enumerate every backend route the gateway
	// proxies to. With the flag off the status codes are unchanged and the
	// bodies are aggregate-only / 404.
	DeepHealthExpose bool                   `yaml:"deep_health_expose"`
	RouteConfigs     map[string]RouteConfig `yaml:"route_configs"` // per-route advanced config
	ReadTimeout      time.Duration          `yaml:"read_timeout"`
	WriteTimeout     time.Duration          `yaml:"write_timeout"`
	IdleTimeout      time.Duration          `yaml:"idle_timeout"`
	UpstreamTimeout  time.Duration          `yaml:"upstream_timeout"`
	MaxBodySize      int64                  `yaml:"max_body_size"`
	AllowedHosts     []string               `yaml:"allowed_hosts"`
}

// Default returns the default gateway configuration.
// Route URLs can be overridden via env vars: AUTH_SERVICE_URL, USERS_SERVICE_URL,
// POLICY_SERVICE_URL, ORG_SERVICE_URL, AUDIT_SERVICE_URL, OAUTH_SERVICE_URL.
// UPSTREAM_TIMEOUT (in seconds) controls the default upstream proxy timeout.
func Default() *Config {
	upstreamTimeout := 30 * time.Second
	if v := os.Getenv("UPSTREAM_TIMEOUT"); v != "" {
		// (#591 F4 R31) accept both bare numbers (legacy seconds semantics)
		// and full durations ("60s", "1h30m"); the old unconditional v+"s"
		// made "60s" parse as "60ss" and silently fall back to 30s.
		d, err1 := time.ParseDuration(v)
		if err1 != nil {
			d, err1 = time.ParseDuration(v + "s")
		}
		if err1 != nil {
			log.Printf("[config] UPSTREAM_TIMEOUT=%q is not a valid duration (e.g. 60 or 60s or 1m30s); falling back to 30s", v)
		} else {
			upstreamTimeout = d
		}
	}

	trustedProxies := []string{}
	if v := os.Getenv("GGID_TRUSTED_PROXIES"); v != "" {
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" {
				trustedProxies = append(trustedProxies, c)
			}
		}
	}

	return &Config{
		Addr:             ":8080",
		TrustedProxies:   trustedProxies,
		MetricsExpose:    envBoolDefault("GGID_METRICS_EXPOSE", false),
		DeepHealthExpose: envBoolDefault("GGID_DEEP_HEALTH_EXPOSE", false),
		DomainSuffix:     "",
		JWKSURL:          "", // empty = use local public key
		JWTIssuer:        "", // empty = accept any issuer (set via env)
		JWTAudience:      "", // empty = skip audience validation (gateway is the resource server for all clients)
		PublicKeyPath:    "configs/rsa_public.pem",
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		Routes: map[string]string{
			"/api/v1/auth":            envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/providers":       envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/identity":        envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/users":           envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/agents":          envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/api/v1/oauth":           envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/api/v1/roles":           envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/permissions":     envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/policies":        envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/orgs":            envOrDefault("ORG_SERVICE_URL", "http://localhost:8071"),
			"/api/v1/audit":           envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/access-requests": envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/departments":     envOrDefault("ORG_SERVICE_URL", "http://localhost:8071"),
			"/api/v1/teams":           envOrDefault("ORG_SERVICE_URL", "http://localhost:8071"),
			"/api/v1/tenants":         envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/impersonate":     envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/organizations":   envOrDefault("ORG_SERVICE_URL", "http://localhost:8071"),
			// (#281 R113) the notifications handlers (incl. the #275
			// tenant-scoped log/rules) live in the IDENTITY service; this
			// routed to auth, whose mux only registers the exact
			// /api/v1/auth/notifications path - /log and /rules 404'd and
			// the #275 fix never executed on the gateway path.
			"/api/v1/notifications": envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/scim":          envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/scim/v2":              envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/system":        envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/provisioning":  envOrDefault("PROVISIONING_SERVICE_URL", "http://localhost:9090"),
			"/api/v1/idp":           envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"), // (#697 R68) flip: implementation lives ONLY in AUTH (idpConfig http.go:342); oauth has zero /api/v1/idp faces
			"/api/v1/webhooks":      envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/org":           envOrDefault("ORG_SERVICE_URL", "http://localhost:8071"),
			"/api/v1/zt":            envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/ztna":          envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/policy":        envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/webauthn":      envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/rate-limits":   envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/sod":           envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			// (#757 R496) risk/* is implemented in the policy service
			// (http.go:225-229, unified_risk_engine) and advertised in both
			// spec surfaces (deploy/openapi.yaml:5229+ and this gateway's
			// own openapi_spec.go) but was never mapped here - every call
			// through the public entrypoint 404'd while the specs promised
			// it. Same for soar/* below (audit http.go:358-360).
			"/api/v1/risk":             envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/soar":             envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/me":               envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/consent":          envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/mfa":              envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/tokens":           envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/introspection":    envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/login-security":   envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/password-history": envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/delegation":       envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/account-linking":  envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			// (#181 R72) "/api/v1/policy-versions" alias dropped: it escaped
			// every admin gate (the /api/v1/policies prefix does not
			// anchor-match) and had zero console consumers - the guarded
			// /api/v1/policies/versions path serves the same feature.
			"/api/v1/device-bindings":   envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/alerts":            envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/event-correlation": envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/role-templates":    envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/scope-management":  envOrDefault("POLICY_SERVICE_URL", "http://localhost:8070"),
			"/api/v1/siem":              envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/security":          envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/admin":             envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/admin/rls":         envOrDefault("IDENTITY_SERVICE_URL", "http://localhost:9002"), // (#697 R68) RLS enable/status/test implemented only in identity (http.go:310-312) and published in openapi.yaml:164-178; keys/rotate shape mismatch left recorded
			// (#712 R73) KB-034 Vault/KMS + backup faces are implemented ONLY
			// in identity (http.go:333-339), published in openapi.yaml:45-59
			// and have console UI (/admin/secrets) - but /api/v1/admin routes
			// to auth, which registers neither: all six paths 404ed via the
			// gateway and were reachable only direct. Longest-prefix split,
			// same pattern as admin/rls.
			"/api/v1/admin/secrets": envOrDefault("IDENTITY_SERVICE_URL", "http://localhost:9002"),
			"/api/v1/admin/backups": envOrDefault("IDENTITY_SERVICE_URL", "http://localhost:9002"),
			"/api/v1/admin/audit":   envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/admin/threats": envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/certificates":  envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/compliance":    envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/settings":      envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/mcp":           envOrDefault("MCP_SERVICE_URL", "http://localhost:9060"),
			"/mcp":                  envOrDefault("MCP_SERVICE_URL", "http://localhost:9060"), // (#950 R56) protocol-advertised resource (handleProtectedResource: baseURL+"/mcp") must resolve through the gateway, not force direct mcp:9060 exposure
			// Frontend calls without service prefix — need rewrite rules in router
			"/api/v1/api-keys":             envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/access-keys":          envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/sessions":             envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/self-service":         envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/api/v1/self-service/privacy": envOrDefault("IDENTITY_SERVICE_URL", "http://localhost:9002"), // (#697 R68) GDPR delete-account exists only in identity (http.go:322); AUTH has no privacy face
			"/api/v1/dashboard":            envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/groups":               envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/flows":                envOrDefault("USERS_SERVICE_URL", "http://localhost:8081"),
			"/api/v1/access-reviews":       envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/activity":             envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			"/api/v1/exports":              envOrDefault("AUDIT_SERVICE_URL", "http://localhost:8072"),
			// Provisioning service handled by gateway stub (no separate service exists)
			"/oauth": envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			// (#692 R67) SAML role split per router.go publicPaths' documented
			// intent (SP at /saml/*, IdP at /saml/idp/*): the AUTH service hosts
			// the real SP stack (metadata/acs/sso/config, saml_handler.go) while
			// OAUTH hosts the IdP skeleton + the IdP-role SLO processor. Routing
			// everything to OAUTH shadowed the real SP implementation - longest
			// prefix keeps /saml/idp and /saml/slo on OAUTH.
			"/saml/idp":                         envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/saml/slo":                         envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/saml":                             envOrDefault("AUTH_SERVICE_URL", "http://localhost:9001"),
			"/.well-known/openid-configuration": envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/.well-known/oauth-authorization-server": envOrDefault("OAUTH_SERVICE_URL", "http://localhost:9005"),
			"/.well-known/oauth-protected-resource":   envOrDefault("MCP_SERVICE_URL", "http://localhost:9060"),
		},
		RouteConfigs: map[string]RouteConfig{
			// Auth needs short timeouts for fast failure on rate-limited requests
			"/api/v1/auth": {
				Timeout: RouteTimeout{
					Read:  5 * time.Second,
					Write: 10 * time.Second,
					Idle:  60 * time.Second,
					Dial:  3 * time.Second,
				},
			},
			// Audit may return large datasets
			"/api/v1/audit": {
				Timeout: RouteTimeout{
					Read:  30 * time.Second,
					Write: 30 * time.Second,
					Idle:  90 * time.Second,
					Dial:  5 * time.Second,
				},
			},
		},
		ReadTimeout:     15 * time.Second,
		WriteTimeout:    30 * time.Second,
		IdleTimeout:     120 * time.Second,
		UpstreamTimeout: upstreamTimeout,
	}
}

// envOrDefault returns the env var value if set and non-empty, otherwise the fallback.
func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envBoolDefault parses a boolean env var (strconv.ParseBool syntax:
// 1/t/T/true/TRUE/True and 0/f/F/false/FALSE/False); unset or unparsable
// values yield the fallback.
func envBoolDefault(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Printf("[config] %s=%q is not a valid boolean (true/false); using %v", key, v, fallback)
		return fallback
	}
	return b
}

// LoadFromEnv overrides config from environment variables.
// All service URLs can be overridden for Docker deployment.
func LoadFromEnv(cfg *Config) *Config {
	if v := os.Getenv("GATEWAY_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := os.Getenv("GATEWAY_DOMAIN_SUFFIX"); v != "" {
		cfg.DomainSuffix = v
	}
	if v, ok := os.LookupEnv("GATEWAY_JWKS_URL"); ok {
		cfg.JWKSURL = v
	}
	if v, ok := os.LookupEnv("GATEWAY_JWT_ISSUER"); ok {
		cfg.JWTIssuer = v
	}
	if v, ok := os.LookupEnv("GATEWAY_JWT_AUDIENCE"); ok {
		cfg.JWTAudience = v
	}
	if v, ok := os.LookupEnv("JWT_PUBLIC_KEY_PATH"); ok {
		cfg.PublicKeyPath = v
	}

	// Service URL overrides — each maps a path prefix to a backend URL
	serviceEnvs := map[string]string{
		"AUTH_SERVICE_URL":        "/api/v1/auth",
		"IDENTITY_SERVICE_URL":    "/api/v1/identity",
		"USERS_SERVICE_URL":       "/api/v1/users",
		"ROLES_SERVICE_URL":       "/api/v1/roles",
		"PERMISSIONS_SERVICE_URL": "/api/v1/permissions",
		"POLICY_SERVICE_URL":      "/api/v1/policies",
		"ORG_SERVICE_URL":         "/api/v1/orgs",
		"AUDIT_SERVICE_URL":       "/api/v1/audit",
		"OAUTH_SERVICE_URL":       "/oauth",
		"SAML_SERVICE_URL":        "/saml",
	}
	for envKey, route := range serviceEnvs {
		if v := os.Getenv(envKey); v != "" {
			cfg.Routes[route] = v
		}
	}
	// OAuth service also hosts /api/v1/oauth and /api/v1/agents paths.
	if v := os.Getenv("OAUTH_SERVICE_URL"); v != "" {
		cfg.Routes["/api/v1/oauth"] = v
		cfg.Routes["/api/v1/agents"] = v
	}

	return cfg
}

// GetRouteTimeout returns the timeout configuration for a given route prefix.
// Falls back to global defaults (ReadTimeout / WriteTimeout) when the route
// has no explicit timeout configured or a field is zero.
func (c *Config) GetRouteTimeout(prefix string) RouteTimeout {
	defaultRead := c.ReadTimeout
	if defaultRead == 0 {
		defaultRead = 15 * time.Second
	}
	defaultWrite := c.WriteTimeout
	if defaultWrite == 0 {
		defaultWrite = 15 * time.Second
	}

	rc, ok := c.RouteConfigs[prefix]
	if !ok {
		return RouteTimeout{
			Read:  defaultRead,
			Write: defaultWrite,
			Idle:  90 * time.Second,
			Dial:  5 * time.Second,
		}
	}
	t := rc.Timeout
	if t.Read == 0 {
		t.Read = defaultRead
	}
	if t.Write == 0 {
		t.Write = defaultWrite
	}
	if t.Idle == 0 {
		t.Idle = 90 * time.Second
	}
	if t.Dial == 0 {
		t.Dial = 5 * time.Second
	}
	return t
}
