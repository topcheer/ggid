package router

// (#950 R56) MCP gateway dead-route + protocol-advertised direct-connect
// nail: the gateway's "/api/v1/mcp" route used to forward the FULL path
// (newGuardedProxy does no prefix strip) while the mcp service mux only
// registers "/mcp" and "/mcp/audit" - a guaranteed 404. Meanwhile
// handleProtectedResource advertises resource = baseURL+"/mcp", and the
// gateway had no "/mcp" route, so every MCP client was forced onto the
// direct mcp:9060 exposure, bypassing the entire gateway middleware chain.
// Fix under test: (1) /api/v1/mcp/* is stripped to /mcp/* before the
// forward; (2) "/mcp" is a routed prefix; (3) "/mcp" is public (MCP
// self-authenticates via JWT or constant-time API key #800 - a gateway
// JWTAuth gate would 401 API-key MCP clients).

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/ggid/ggid/services/gateway/internal/config"
)

func r950Gateway(t *testing.T) (*Gateway, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	mcpBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{}}`))
	}))
	t.Cleanup(mcpBackend.Close)

	cfg := config.Default()
	cfg.Routes = map[string]string{
		"/api/v1/mcp": mcpBackend.URL,
		"/mcp":        mcpBackend.URL,
	}
	return New(cfg, mustTestJWKS(t)), &paths
}

// TestMCPGatewayRoute_Rewritten_R950: /api/v1/mcp must reach the backend as
// /mcp (the mcp mux pattern). Before the fix the forward kept /api/v1/mcp
// and the real mcp service answered 404 - a dead route.
func TestMCPGatewayRoute_Rewritten_R950(t *testing.T) {
	gw, paths := r950Gateway(t)
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, adminRequest(http.MethodPost, "/api/v1/mcp"))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/mcp must proxy through, got %d body=%s", w.Code, w.Body.String())
	}
	if len(*paths) != 1 || (*paths)[0] != "/mcp" {
		t.Fatalf("backend must see the rewritten path /mcp, got %v", *paths)
	}
}

// TestMCPGatewaySubpath_Rewritten_R950: /api/v1/mcp/audit must arrive as
// /mcp/audit (the second mux pattern).
func TestMCPGatewaySubpath_Rewritten_R950(t *testing.T) {
	gw, paths := r950Gateway(t)
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, adminRequest(http.MethodPost, "/api/v1/mcp/audit"))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/mcp/audit must proxy through, got %d body=%s", w.Code, w.Body.String())
	}
	if len(*paths) != 1 || (*paths)[0] != "/mcp/audit" {
		t.Fatalf("backend must see /mcp/audit, got %v", *paths)
	}
}

// TestMCPAdvertisedPathRoutesThroughGateway_R950: the protocol-advertised
// resource URL (baseURL+"/mcp") must resolve at the gateway WITHOUT a JWT
// (public path; MCP authenticates itself). Before the fix there was no
// /mcp route at all - clients had to direct-connect mcp:9060.
func TestMCPAdvertisedPathRoutesThroughGateway_R950(t *testing.T) {
	gw, paths := r950Gateway(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil) // NO Authorization header
	gw.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /mcp (public, MCP self-auth) must proxy through, got %d body=%s", w.Code, w.Body.String())
	}
	if len(*paths) != 1 || (*paths)[0] != "/mcp" {
		t.Fatalf("backend must see /mcp, got %v", *paths)
	}
}

// TestMCPPathIsPublic_R950: the publicPaths entry itself - without it the
// gateway JWTAuth layer would 401 API-key-style MCP clients (Bearer <static
// key>, #800) before MCP's own auth could run.
func TestMCPPathIsPublic_R950(t *testing.T) {
	for _, p := range publicPaths {
		if p == "/mcp" {
			return
		}
	}
	t.Fatal("/mcp must stay in publicPaths - MCP self-authenticates (JWT + constant-time API key)")
}
