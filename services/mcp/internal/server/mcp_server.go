// Package server implements the MCP protocol (JSON-RPC 2.0 over SSE).
package server

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sync/singleflight"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/services/mcp/internal/client"
	"github.com/ggid/ggid/services/mcp/internal/tools"

	"github.com/golang-jwt/jwt/v5"

	ggmiddleware "github.com/ggid/ggid/pkg/middleware"
)

// Server is the MCP protocol server.
type Server struct {
	cli       *client.Client
	registry  *tools.Registry
	scopes    []string // default scopes from env (fallback when token has no scope)
	jwtSecret []byte
	jwtIssuer string
	jwksURL   string         // JWKS endpoint for RS256 verification (empty = dev bypass)
	apiKey    string         // static API key for service-to-service auth (no JWT)
	auditLog  *AgentAuditLog // structured agent audit
}

// New creates an MCP server with the given Gateway client.
func New(cli *client.Client) *Server {
	return &Server{
		cli:       cli,
		registry:  tools.NewRegistry(),
		scopes:    parseScopesFromEnv(),
		jwtSecret: parseJWTSecretFromEnv(),
		jwtIssuer: os.Getenv("JWT_ISSUER"),
		jwksURL:   os.Getenv("JWKS_URL"),
		apiKey:    os.Getenv("MCP_API_KEY"),
		auditLog:  NewAgentAuditLog(),
	}
}

// ListenAndServe starts the HTTP server with JWT auth + SSE endpoint for MCP.
func (s *Server) ListenAndServe(addr string) error {
	return s.serve(addr, nil)
}

// Serve starts the server and gracefully drains when ctx is cancelled
// (#77 R35: SIGTERM previously killed the process immediately, dropping
// all in-flight tools/call requests mid-gateway-round-trip).
func (s *Server) Serve(ctx context.Context, addr string) error {
	return s.serve(addr, ctx)
}

// buildHandler mounts the standard middleware chain around mux:
// RequestID(SecurityHeaders(BodyLimit(16MB)(recover))). Recover is innermost
// so panicking handlers still get request IDs and security headers.
// (#789 M3 R33) the chain once shipped unwired - srv.Handler kept the bare
// mux wrapper while this chain was built beside it (dead code).
func (s *Server) buildHandler(mux http.Handler) http.Handler {
	var handler http.Handler = s.recoverMiddleware(mux)
	handler = ggmiddleware.BodyLimit(16 << 20)(handler) // 16MB global cap (per-route /mcp 4MB stays stricter)
	handler = ggmiddleware.SecurityHeaders(handler)
	handler = ggmiddleware.RequestID(handler)
	return handler
}

func (s *Server) serve(addr string, ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.jwtAuth(s.handleMCP))
	mux.HandleFunc("/mcp/audit", s.jwtAuth(s.HandleAuditQuery))
	mux.HandleFunc("/.well-known/oauth-protected-resource", s.handleProtectedResource)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})
	srv := &http.Server{
		Addr:        addr,
		Handler:     s.buildHandler(mux), // (#789 M3 R33 + completeness) was the bare recoverMiddleware(mux) - twice: the chain once shipped unwired
		ReadTimeout: 15 * time.Second,
		// (#800 R38) tools/call round-trips through the gateway client; a 15s
		// write cap killed the connection mid-call and the recoverMiddleware
		// -32603 envelope went to a dead socket (client saw a TCP reset, not a
		// protocol error). 60s matches the org/policy timeout rationale
		// (no streaming routes; tool calls can legitimately outlast 15s).
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	if ctx == nil {
		return srv.ListenAndServe()
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// recoverMiddleware converts a panicking handler into a JSON-RPC -32603
// internal error envelope (#77 R35): previously a panic in a tool handler
// dropped the connection with no envelope, leaving the MCP client without
// any protocol-level error.
func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil && !isErrAbortHandler(rec) {
				log.Printf("panic in MCP handler %s %s: %v", r.Method, r.URL.Path, rec)
				writeJSONRPCError(w, nil, -32603, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// isErrAbortHandler reports whether a recovered panic value is
// http.ErrAbortHandler (directly or wrapped). net/http aborts the request
// silently for that sentinel, so it must not be turned into a JSON-RPC
// envelope; errors.Is is used because recovered values may be wrapped.
func isErrAbortHandler(rec any) bool {
	err, ok := rec.(error)
	return ok && errors.Is(err, http.ErrAbortHandler)
}

// jwtAuth middleware validates a Bearer JWT token before allowing MCP requests.
// In dev mode (no JWT_SECRET set), auth is optional but logged.
func (s *Server) jwtAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Skip auth for healthz (handled separately).
		if r.URL.Path == "/healthz" {
			next(w, r)
			return
		}

		// Extract Bearer token.
		authHeader := r.Header.Get("Authorization")

		// Static API key check (for service-to-service / MCP clients without JWT).
		// (#800 R38) two fixes: (1) constant-time comparison - a bare == on the
		// Authorization header leaks a timing side channel byte-by-byte;
		// (2) the static key used to drop straight into next() with NO identity
		// in the context, so audit logs could not distinguish callers and tools
		// ran on env-default scopes. Now a synthetic service identity
		// (sub=svc:mcp + key fingerprint) is injected; a full per-key identity
		// model remains a design-level change tracked on the issue.
		if s.apiKey != "" {
			got := authHeader
			want := "Bearer " + s.apiKey
			keyMatches := subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
			if keyMatches {
				ctx := context.WithValue(r.Context(), ctxKeyUserID{}, "svc:mcp:"+keyFingerprint(s.apiKey))
				next(w, r.WithContext(ctx))
				return
			}
		}

		if !strings.HasPrefix(authHeader, "Bearer ") {
			// SECURITY: fail-closed — require authentication when JWT_SECRET is configured.
			// When no secret is configured, only allow if GGID_ENV is explicitly set to dev/test
			// AND no static API key is configured: a configured MCP_API_KEY means the operator
			// requires auth, so an unknown credential must never fall through to the dev bypass.
			if len(s.jwtSecret) == 0 && s.apiKey == "" {
				env := os.Getenv("GGID_ENV")
				if env == "dev" || env == "test" {
					log.Printf("MCP WARNING: no JWT_SECRET configured (GGID_ENV=%s) — allowing unauthenticated request from %s", env, r.RemoteAddr)
					next(w, r)
					return
				}
				// Production fail-closed
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"jsonrpc": "2.0", "error": map[string]any{
						"code": -32001, "message": "authentication required: JWT_SECRET not configured",
					},
				})
				return
			}
			// RFC 9728: return WWW-Authenticate header so MCP clients can
			// auto-discover the OAuth2 authorization server via DCR.
			baseURL := resolveBaseURL(r)
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="OAuth", resource_metadata="%s/.well-known/oauth-protected-resource", error="invalid_token", error_description="Missing or invalid access token"`, baseURL))
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"jsonrpc": "2.0", "error": map[string]any{
					"code": -32001, "message": "authorization required: Bearer token expected",
				},
			})
			return
		}

		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")

		// If no secret configured, skip validation only in dev/test mode — and never when a
		// static API key is configured (a non-matching key would otherwise be accepted).
		if len(s.jwtSecret) == 0 && s.apiKey == "" {
			env := os.Getenv("GGID_ENV")
			if env == "dev" || env == "test" {
				log.Printf("MCP WARNING: no JWT_SECRET — token accepted without validation (GGID_ENV=%s)", env)
				next(w, r)
				return
			}
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"jsonrpc": "2.0", "error": map[string]any{
					"code": -32001, "message": "authentication required",
				},
			})
			return
		}

		// Parse and validate JWT (supports HMAC symmetric and RSA asymmetric).
		claims := jwt.MapClaims{}

		// Check token algorithm from header to decide validation path.
		var err error
		// Quick header peek to detect RS256 without full parse.
		headerParts := strings.SplitN(tokenStr, ".", 2)
		isRS256 := false
		if len(headerParts) == 2 {
			headerJSON, _ := base64.RawURLEncoding.DecodeString(headerParts[0])
			if strings.Contains(string(headerJSON), "RS256") {
				isRS256 = true
			}
		}

		if isRS256 && s.jwksURL == "" {
			// SECURITY: fail-closed — RS256 tokens require JWKS for verification.
			// Do not accept unsigned tokens in any environment.
			// (#425 R219) use the JSON-RPC envelope the other errors in
			// this middleware emit instead of a bare http.Error that
			// mislabels a JSON body as text/plain.
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"jsonrpc": "2.0",
				"error": map[string]any{
					"code": -32001, "message": "jwks_not_configured: RS256 tokens require JWKS",
				},
			})
			return
		} else {
			// SECURITY: Only allow one algorithm family — HS256 for symmetric,
			// RS256 for asymmetric. Never accept both to prevent algorithm
			// confusion attacks (e.g., signing RS256 token with HMAC secret).
			var validMethods []string
			if s.jwksURL != "" {
				validMethods = []string{"RS256"}
			} else {
				validMethods = []string{"HS256"}
			}
			parserOpts := []jwt.ParserOption{
				jwt.WithValidMethods(validMethods),
				jwt.WithExpirationRequired(),
			}
			if s.jwtIssuer != "" {
				parserOpts = append(parserOpts, jwt.WithIssuer(s.jwtIssuer))
			}
			_, err = jwt.NewParser(parserOpts...).ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
				if _, ok := t.Method.(*jwt.SigningMethodHMAC); ok {
					return s.jwtSecret, nil
				}
				if _, ok := t.Method.(*jwt.SigningMethodRSA); ok {
					if s.jwksURL != "" {
						return s.fetchJWKSKey(t)
					}
				}
				return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
			})
		}

		if err != nil {
			log.Printf("MCP auth: invalid JWT from %s: %v", r.RemoteAddr, err)
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"jsonrpc": "2.0", "error": map[string]any{
					"code": -32001, "message": "invalid or expired token",
				},
			})
			return
		}

		// Inject identity info into request context.
		ctx := r.Context()
		ctx = context.WithValue(ctx, ctxKeyToken{}, tokenStr)
		ctx = context.WithValue(ctx, ctxKeyUserID{}, claims["sub"])
		ctx = context.WithValue(ctx, ctxKeyTenantID{}, claims["tenant_id"])
		ctx = context.WithValue(ctx, ctxKeyScopes{}, claims["scope"])
		// Also extract permissions array for tool filtering (M2M/role-based tokens).
		if perms, ok := claims["permissions"].([]any); ok {
			permStrs := make([]string, 0, len(perms))
			for _, p := range perms {
				if ps, ok := p.(string); ok {
					permStrs = append(permStrs, ps)
				}
			}
			ctx = context.WithValue(ctx, ctxKeyPerms{}, permStrs)
		}

		// Agent identity: extract agent-specific claims for scope enforcement + audit.
		if isAgent, ok := claims["is_agent_token"].(bool); ok && isAgent {
			// (#312 R129 sa-239) agent tokens minted before the tenant
			// binding existed carry no tenant_id - fail closed in lockstep
			// with VerifyAgentToken (forces re-mint) instead of accepting
			// unbound tokens via this independent MapClaims parse.
			if tid, _ := claims["tenant_id"].(string); tid == "" {
				log.Printf("MCP auth: agent token without tenant binding rejected")
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"jsonrpc": "2.0", "error": map[string]any{
						"code": -32001, "message": "invalid or expired token",
					},
				})
				return
			}
			agentID, _ := claims["agent_id"].(string)
			agentType, _ := claims["agent_type"].(string)
			actSub, _ := claims["act_sub"].(string)
			ctx = context.WithValue(ctx, ctxKeyAgentID{}, agentID)
			ctx = context.WithValue(ctx, ctxKeyAgentType{}, agentType)
			ctx = context.WithValue(ctx, ctxKeyActorSub{}, actSub)

			// MCP server authorization: if token has mcp_servers claim, verify this server is allowed.
			// (#875 R71) fail-closed floor: an AGENT token must carry an explicit
			// mcp_servers claim - an agent token without one used to skip this
			// check entirely. Human/service tokens are unaffected.
			mcpServers, hasMCPClaim := claims["mcp_servers"].([]any)
			if agentID != "" && !hasMCPClaim {
				log.Printf("MCP auth: agent token without mcp_servers claim rejected (agent=%s)", agentID)
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"jsonrpc": "2.0", "error": map[string]any{
						"code": -32001, "message": "agent token missing mcp_servers authorization",
					},
				})
				return
			}
			if ok := hasMCPClaim; ok && len(mcpServers) > 0 {
				allowed := false
				for _, s := range mcpServers {
					if fmt.Sprintf("%v", s) == r.Host || fmt.Sprintf("%v", s) == "*" {
						allowed = true
						break
					}
				}
				if !allowed {
					log.Printf("MCP auth: agent %s not authorized for this MCP server", agentID)
					writeJSON(w, http.StatusForbidden, map[string]any{
						"jsonrpc": "2.0", "error": map[string]any{
							"code": -32002, "message": "agent not authorized for this MCP server",
						},
					})
					return
				}
			}

			log.Printf("MCP auth: agent token accepted agent_id=%s type=%s delegated_by=%s", agentID, agentType, actSub)
		}

		next(w, r.WithContext(ctx))
	}
}

// Context keys for MCP auth.
// keyFingerprint (#800 R38) derives a short stable identity for a static
// service key so audit rows can distinguish WHICH shared key authorized a
// call without ever logging the key itself.
func keyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

type ctxKeyUserID struct{}
type ctxKeyTenantID struct{}
type ctxKeyScopes struct{}
type ctxKeyPerms struct{}
type ctxKeyAgentID struct{}
type ctxKeyAgentType struct{}
type ctxKeyActorSub struct{}
type ctxKeyToken struct{}

// getUserFromContext extracts authenticated user info from request context.
func getUserFromContext(ctx context.Context) (userID, tenantID string) {
	if v, ok := ctx.Value(ctxKeyUserID{}).(string); ok {
		userID = v
	}
	if v, ok := ctx.Value(ctxKeyTenantID{}).(string); ok {
		tenantID = v
	}
	return
}

// getAgentFromContext extracts agent identity info. Returns agentID="" if not an agent token.
func getAgentFromContext(ctx context.Context) (agentID, agentType, actorSub string) {
	if v, ok := ctx.Value(ctxKeyAgentID{}).(string); ok {
		agentID = v
	}
	if v, ok := ctx.Value(ctxKeyAgentType{}).(string); ok {
		agentType = v
	}
	if v, ok := ctx.Value(ctxKeyActorSub{}).(string); ok {
		actorSub = v
	}
	return
}

// scopesFromContext extracts the token's scope claim + permissions as []string.
// Falls back to server's default scopes from env.
func (s *Server) scopesFromContext(ctx context.Context) []string {
	var all []string
	if scopeStr, ok := ctx.Value(ctxKeyScopes{}).(string); ok && scopeStr != "" {
		all = append(all, strings.Fields(scopeStr)...)
	}
	if perms, ok := ctx.Value(ctxKeyPerms{}).([]string); ok {
		all = append(all, perms...)
	}
	if len(all) > 0 {
		return all
	}
	return s.scopes
}

// auditToolCall logs an MCP tool invocation for security audit.
// Captures agent identity when the caller is an AI agent token.
func (s *Server) auditToolCall(ctx context.Context, toolName string, args map[string]any, result any, err error) {
	userID, tenantID := getUserFromContext(ctx)
	agentID, agentType, actorSub := getAgentFromContext(ctx)
	status := "success"
	if err != nil {
		status = "error"
	}

	// Structured audit entry.
	entry := &AgentAuditEntry{
		Timestamp: time.Now().UTC(),
		Tool:      toolName,
		Status:    status,
		UserID:    userID,
		TenantID:  tenantID,
		AgentID:   agentID,
		AgentType: agentType,
		ActorSub:  actorSub,
		Args:      args,
	}
	s.auditLog.Append(entry)

	if agentID != "" {
		log.Printf("MCP audit: tool=%s AGENT id=%s type=%s delegated_by=%s tenant=%s status=%s",
			toolName, agentID, agentType, actorSub, tenantID, status)
	} else {
		log.Printf("MCP audit: tool=%s user=%s tenant=%s status=%s",
			toolName, userID, tenantID, status)
	}
}

// handleMCP processes JSON-RPC 2.0 requests over HTTP POST.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"jsonrpc": "2.0", "error": map[string]any{"code": -32600, "message": "only POST supported"},
		})
		return
	}

	var req jsonRPCRequest
	// (#599 R33) no body cap existed anywhere in the service: ReadTimeout
	// bounds time, not bytes - a JWT-authenticated client could stream a
	// multi-GB body into json.Decoder's incremental buffer within the 15s
	// window (memory-exhaustion DoS). 4MB matches the largest legitimate
	// MCP tool payload class.
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONRPCError(w, nil, -32700, "parse error")
		return
	}

	// Handle notification (no id) — just ignore
	if req.ID == nil {
		return
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{"name": "ggid-mcp", "version": "1.0.0"},
			},
		})
	case "tools/list":
		available := s.registry.FilterByScopes(s.scopesFromContext(r.Context()))
		toolList := make([]map[string]any, len(available))
		for i, t := range available {
			toolList[i] = map[string]any{
				"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
			}
		}
		writeJSON(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{"tools": toolList},
		})
	case "tools/call":
		s.handleToolCall(w, r, &req)
	default:
		writeJSONRPCError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func (s *Server) handleToolCall(w http.ResponseWriter, r *http.Request, req *jsonRPCRequest) {
	var params struct {
		Name string         `json:"name"`
		Args map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSONRPCError(w, req.ID, -32602, "invalid params")
		return
	}

	tool, ok := s.registry.Find(params.Name)
	if !ok {
		writeJSONRPCError(w, req.ID, -32602, "unknown tool: "+params.Name)
		return
	}

	// Scope check: use token scopes (agent-scoped) instead of server default.
	tokenScopes := s.scopesFromContext(r.Context())
	available := s.registry.FilterByScopes(tokenScopes)
	found := false
	for _, t := range available {
		if t.Name == params.Name {
			found = true
			break
		}
	}
	if !found {
		// (#877 R72) authz-family code, not -32603 (JSON-RPC internal error):
		// a scope denial is a client-permission outcome, letting callers
		// branch retry-vs-request-permission. -3200N sequence: 01 auth,
		// 02 server allowlist, 03 tool scopes.
		writeJSONRPCError(w, req.ID, -32003, "insufficient scopes for tool: "+params.Name)
		return
	}

	// Use per-request client with caller's JWT if available (falls back to shared static token).
	reqClient := s.cli
	if token, ok := r.Context().Value(ctxKeyToken{}).(string); ok && token != "" {
		_, tid := getUserFromContext(r.Context())
		reqClient = client.New(s.cli.GatewayURL(), token, tid)
	}
	result, err := tool.Handler(r.Context(), reqClient, params.Args)

	// Audit: log every tool call with user identity.
	s.auditToolCall(r.Context(), params.Name, params.Args, result, err)

	if err != nil {
		writeJSON(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0", ID: req.ID,
			Result: map[string]any{
				"isError": true,
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("tool error: %v", err)},
				},
			},
		})
		return
	}

	content, _ := json.MarshalIndent(result, "", "  ")
	writeJSON(w, http.StatusOK, jsonRPCResponse{
		JSONRPC: "2.0", ID: req.ID,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(content)},
			},
		},
	})
}

// parseScopesFromEnv reads MCP_SCOPES env var (comma-separated).
// Defaults to ["admin"] for local development.
func parseScopesFromEnv() []string {
	s := os.Getenv("MCP_SCOPES")
	if s == "" {
		// SECURITY: Default to empty (no scopes) rather than "admin".
		// Tokens without explicit scopes get no MCP tool access.
		return []string{}
	}
	parts := strings.Split(s, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	if len(result) == 0 {
		return []string{} // SECURITY: fail-closed — no scopes from env
	}
	return result
}

// parseJWTSecretFromEnv reads JWT_SECRET or GGID_INTERNAL_SECRET for token validation.
func parseJWTSecretFromEnv() []byte {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		secret = os.Getenv("GGID_INTERNAL_SECRET")
	}
	if secret == "" {
		env := os.Getenv("GGID_ENV")
		if env != "" && env != "test" && env != "dev" {
			log.Fatal("MCP: JWT_SECRET or GGID_INTERNAL_SECRET must be set in non-dev environment (GGID_ENV=" + env + ")")
		}
		return nil // dev mode — no auth enforcement
	}
	return []byte(secret)
}

// JSON-RPC types

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   any    `json:"error,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeJSONRPCError(w http.ResponseWriter, id any, code int, msg string) {
	log.Printf("MCP error [%d]: %s", code, msg)
	writeJSON(w, http.StatusOK, jsonRPCResponse{
		JSONRPC: "2.0", ID: id,
		Error: map[string]any{"code": code, "message": msg},
	})
}

// suppress unused import in case time isn't used in future refactor
var _ time.Duration

// jwksCache caches JWKS keys with a 5-minute TTL.
//
// (#834 R51) three defects fixed in one pass, mirroring the gateway
// JWKSClient (R152) and auth geofencing (#683 R64) canons:
//   - kid miss after issuer rotation retried the HTTP fetch on EVERY
//     request (now rate-limited to one attempt per 30s);
//   - fetch failure had no negative-cache effect while the cache was
//     cold/expired - an oauth outage meant every request hung on a 10s
//     timeout GET (the 30s miss throttle bounds that too);
//   - concurrent misses each fetched independently (singleflight now
//     collapses them; fetchedAt only advances on SUCCESS, so a failing
//     upstream keeps the old keys serving).
var jwksCache struct {
	sync.RWMutex
	keys          map[string]*rsa.PublicKey
	fetchedAt     time.Time
	lastMissFetch time.Time // last kid-miss-triggered fetch attempt
}

var jwksFetchGroup singleflight.Group

// jwksHTTPClient is package-level (#603 R35 canon): no per-call Transport
// churn, connection reuse across requests.
var jwksHTTPClient = &http.Client{Timeout: 10 * time.Second}

// fetchJWKSKey fetches the RSA public key from the JWKS endpoint for RS256 verification.
// Caches keys for 5 minutes to avoid repeated HTTP calls.
func (s *Server) fetchJWKSKey(t *jwt.Token) (any, error) {
	if s.jwksURL == "" {
		return nil, fmt.Errorf("JWKS_URL not configured")
	}

	kid, _ := t.Header["kid"].(string)

	// Check cache (5-minute TTL)
	jwksCache.RLock()
	if jwksCache.keys != nil && time.Since(jwksCache.fetchedAt) < 5*time.Minute {
		if key, ok := jwksCache.keys[kid]; ok {
			jwksCache.RUnlock()
			return key, nil
		}
	}
	jwksCache.RUnlock()

	// (#834 R51) rate-limit miss-triggered fetches to one per 30s: a
	// rotation window (or a failing upstream) no longer turns every
	// request into a synchronous fetch.
	jwksCache.Lock()
	if time.Since(jwksCache.lastMissFetch) < 30*time.Second {
		stale := jwksCache.keys[kid] // best-effort: serve stale key if present
		jwksCache.Unlock()
		if stale != nil {
			return stale, nil
		}
		return nil, fmt.Errorf("key not found for kid %s (fetch throttled, retry after 30s)", kid)
	}
	jwksCache.lastMissFetch = time.Now()
	jwksCache.Unlock()

	// singleflight: concurrent misses share one fetch.
	v, err, _ := jwksFetchGroup.Do("jwks", func() (any, error) {
		resp, err := jwksHTTPClient.Get(s.jwksURL)
		if err != nil {
			return nil, fmt.Errorf("JWKS fetch failed: %w", err)
		}
		defer resp.Body.Close()

		var jwks struct {
			Keys []struct {
				KTY string `json:"kty"`
				KID string `json:"kid"`
				N   string `json:"n"`
				E   string `json:"e"`
			} `json:"keys"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&jwks); err != nil {
			return nil, fmt.Errorf("JWKS decode failed: %w", err)
		}
		keys := make(map[string]*rsa.PublicKey)
		for _, k := range jwks.Keys {
			if k.KTY != "RSA" {
				continue
			}
			nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
			if err != nil {
				continue
			}
			eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
			if err != nil {
				continue
			}
			pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: int(new(big.Int).SetBytes(eBytes).Int64())}
			keys[k.KID] = pub
		}
		// fetchedAt only advances on success (#834): a failing upstream
		// keeps stale keys answering instead of hard-failing every check.
		jwksCache.Lock()
		jwksCache.keys = keys
		jwksCache.fetchedAt = time.Now()
		jwksCache.Unlock()
		return keys[kid], nil
	})
	if err != nil {
		return nil, err
	}
	if key, ok := v.(*rsa.PublicKey); ok && key != nil {
		return key, nil
	}
	return nil, fmt.Errorf("key not found for kid: %s", kid)
}

// resolveBaseURL returns the external base URL for this deployment.
// It checks OAUTH_ISSUER_URL env var first, then derives from the request
// Host header and forwarded-proto to support any domain without hardcoding.
func resolveBaseURL(r *http.Request) string {
	if u := os.Getenv("OAUTH_ISSUER_URL"); u != "" {
		return u
	}
	// (#570 E3 R325) X-Forwarded-Proto is client-forgeable and previously
	// forced the https scheme (and the value lands in WWW-Authenticate
	// resource_metadata that MCP clients auto-follow). Scheme now derives
	// from the actual transport only; deployments behind a TLS terminator
	// should pin OAUTH_ISSUER_URL above.
	scheme := "https"
	if r.TLS == nil {
		scheme = "http"
	}
	return scheme + "://" + r.Host
}

// handleProtectedResource returns OAuth2 protected resource metadata per
// MCP 2025-03-26 spec. This lets MCP clients auto-discover the authorization
// server and perform DCR + token flow without manual configuration.
//
// GET /.well-known/oauth-protected-resource
func (s *Server) handleProtectedResource(w http.ResponseWriter, r *http.Request) {
	// Determine the base URL from the request or gateway env.
	baseURL := resolveBaseURL(r)

	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 baseURL + "/mcp",
		"authorization_servers":    []string{baseURL},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "GGID IAM MCP Server",
		"resource_documentation":   baseURL + "/docs",
	})
}
