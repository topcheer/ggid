package middleware

import (
	"net/http"
	"strings"
)

// IsWebSocketRequest detects whether the request is a WebSocket upgrade
// (strict RFC 6455 predicate: Upgrade: websocket + Connection: upgrade).
//
// (#752 R493) Extracted from wsproxy.go, which was removed as dead code
// (WebSocketProxy/WebSocketInterceptor had zero production mounts and would
// have bypassed the whole auth/header-sanitization chain if ever mounted
// casually). This predicate is live: the timeout middleware delegates to it
// (isWebSocketUpgrade) to exempt upgraded connections from route timeouts.
func IsWebSocketRequest(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	hasConnection := false
	for _, v := range r.Header.Values("Connection") {
		if strings.Contains(strings.ToLower(v), "upgrade") {
			hasConnection = true
			break
		}
	}
	return hasConnection
}
