package httpserver

// (#991 R70) pin, end-to-end service side: the audit WS endpoint must accept
// a WebSocket upgrade through the PRODUCTION chain shape from cmd/main.go
// (RequestID(PanicRecovery(...))). The existing ws tests mount HandleWebSocket
// on a bare mux — green while production was broken, because panicWriter
// truncated the Hijack walk (coder/websocket hijacker() walks the Unwrap
// chain). Pre-fix this dial failed with a handshake error.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/services/audit/internal/service"
)

func TestWebSocketThroughProductionChain_r991(t *testing.T) {
	mockRepo := &mockRepo{}
	svc := service.NewAuditService(mockRepo)
	httpServer := NewHTTPServer(svc)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/audit/ws", httpServer.HandleWebSocket)

	// Mirror audit cmd/main.go:282 chain shape.
	stack := middleware.RequestID(middleware.PanicRecovery(mux))
	ts := httptest.NewServer(stack)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/audit/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial through production chain failed (pre-fix: panicWriter broke the Hijack walk): %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	// The handler greets with a connected message; a read proves the
	// upgraded connection is functional, not just handshake-accepted.
	readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
	defer readCancel()
	if _, _, err := c.Read(readCtx); err != nil {
		t.Fatalf("reading connected event through upgraded conn: %v", err)
	}
}
