// Package tools defines MCP tools exposed to LLM agents.
package tools

import (
	"context"
	"fmt"
	"math"
	"sync"

	"github.com/ggid/ggid/services/mcp/internal/client"
)

// Tool represents a single MCP tool callable by LLM agents.
type Tool struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	InputSchema    map[string]any `json:"inputSchema"`
	RequiredScopes []string       `json:"-"`
	Handler        ToolHandler    `json:"-"`
}

// ToolHandler executes a tool and returns its result.
type ToolHandler func(ctx context.Context, c *client.Client, args map[string]any) (any, error)

// Registry holds all registered tools.
type Registry struct {
	mu    sync.RWMutex
	tools []Tool
}

// NewRegistry creates and populates the tool registry with all tools.
func NewRegistry() *Registry {
	r := &Registry{}
	r.register(userTools...)
	r.register(roleTools...)
	r.register(policyTools...)
	r.register(auditTools...)
	r.register(adminTools...)
	r.register(extendedAdminTools...)
	return r
}

func (r *Registry) register(tools ...Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools = append(r.tools, tools...)
}

// All returns every registered tool.
// (#494 R282) copy-on-read under the same lock as register: the exported
// RegisterTool made the collection mutable at any time while per-request
// readers iterated it lock-free (concurrent map/slice read-write panic
// the moment anyone registers at runtime).
func (r *Registry) All() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, len(r.tools))
	copy(out, r.tools)
	return out
}

// FilterByScopes returns only tools whose RequiredScopes are satisfied.
func (r *Registry) FilterByScopes(scopes []string) []Tool {
	scopeSet := make(map[string]bool, len(scopes))
	for _, s := range scopes {
		scopeSet[s] = true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var available []Tool
	for _, t := range r.tools {
		// SECURITY: Tools with no RequiredScopes should NOT be accessible
		// to anyone - they must explicitly declare required scopes.
		if len(t.RequiredScopes) == 0 {
			continue // Skip tools with no scope requirements
		}
		// Even admin scopes must satisfy RequiredScopes - this prevents
		// tenant:admin from tenant A from accessing tools intended for tenant B.
		if hasAllScopes(scopeSet, t.RequiredScopes) {
			available = append(available, t)
		}
	}
	return available
}

// Find returns a tool by name.
func (r *Registry) Find(name string) (*Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for i := range r.tools {
		if r.tools[i].Name == name {
			tool := r.tools[i]
			return &tool, true
		}
	}
	return nil, false
}

func hasAllScopes(have map[string]bool, need []string) bool {
	// SECURITY: If RequiredScopes is nil, treat it as empty (no access allowed)
	// (#838 R52) an empty NON-nil slice ([]string{}) also means no scopes
	// were declared - previously it fail-opened and any authenticated user
	// could invoke the tool. A tool available to everyone must declare its
	// scopes explicitly.
	if len(need) == 0 {
		return false
	}
	for _, s := range need {
		if !have[s] {
			return false
		}
	}
	return true
}

// argStr extracts a string arg, returning "" if missing.
func argStr(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

// argPathID extracts an ID arg destined for URL path interpolation and
// validates its charset. (#896 R32) Raw argStr values were concatenated
// into gateway request paths, so a crafted value ("../users/<uuid>",
// "x?admin=1", "a#b") rewrote the outbound route past the tool's
// scope-declared surface: gateway RBAC judges the raw path, and the
// query/fragment forms inject parameters with no privilege at all.
// The allowlist charset [A-Za-z0-9_-] admits UUIDs and opaque IDs while
// making dot-segment, separator, and escape injection impossible.
func argPathID(args map[string]any, key string) (string, bool) {
	v, ok := args[key]
	if !ok {
		return "", false
	}
	s := fmt.Sprintf("%v", v)
	if s == "" || len(s) > 128 {
		return "", false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return "", false
		}
	}
	return s, true
}

// argAny extracts an arg with a default value.
func argAny(args map[string]any, key string, def any) any {
	if v, ok := args[key]; ok {
		return v
	}
	return def
}

// argStrSlice extracts a []string arg, accepting []any or []string.
func argStrSlice(args map[string]any, key string) []string {
	if v, ok := args[key]; ok {
		switch s := v.(type) {
		case []string:
			return s
		case []any:
			result := make([]string, 0, len(s))
			for _, item := range s {
				result = append(result, fmt.Sprintf("%v", item))
			}
			return result
		}
	}
	return nil
}

// argInt extracts an int arg. (#896 R32) Out-of-range, non-finite, or
// fractional numerics fall back to def: float64 values beyond int range
// convert to implementation-defined saturating results, and negatives
// flowed into page/limit query strings unvalidated.
func argInt(args map[string]any, key string, def int) int {
	if v, ok := args[key]; ok {
		switch n := v.(type) {
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 1e9 || n != math.Trunc(n) {
				return def
			}
			return int(n)
		case int:
			if n < 0 || n > 1e9 {
				return def
			}
			return n
		}
	}
	return def
}

// RegisterTool is the exported wrapper for register, allowing external
// packages (e.g., tests in server package) to register test tools.
func (r *Registry) RegisterTool(tools ...Tool) {
	r.register(tools...)
}

// findRoleIDByKey searches a roles list response for a role with matching key.
func findRoleIDByKey(rolesResp any, key string) string {
	m, ok := rolesResp.(map[string]any)
	if !ok {
		return ""
	}
	roles, ok := m["roles"].([]any)
	if !ok {
		return ""
	}
	for _, r := range roles {
		rm, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if rk, _ := rm["key"].(string); rk == key {
			if id, _ := rm["id"].(string); id != "" {
				return id
			}
		}
	}
	return ""
}
