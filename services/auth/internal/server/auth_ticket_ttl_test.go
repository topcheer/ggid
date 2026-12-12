package server

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	githubredis "github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/services/auth/internal/service"
)

// The ticket window is a published contract for native clients (Veridica
// #5727 asked for 60-120s); pin it so a casual edit cannot silently tighten it.
func TestIssueAuthTicketUsesThePublishedLifetime(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	h := &Handler{rdb: rdb}

	ticket, err := h.issueAuthTicket(context.Background(), uuid.New(), uuid.New(), nil)
	if err != nil {
		t.Fatalf("issueAuthTicket: %v", err)
	}
	ttl := mr.TTL("auth_ticket:" + ticket)
	if ttl <= 0 || ttl > service.AuthTicketTTL {
		t.Fatalf("ticket TTL %s, want (0, %s]", ttl, service.AuthTicketTTL)
	}
	if service.AuthTicketTTL != 60*time.Second {
		t.Fatalf("AuthTicketTTL = %s, want 60s as communicated to Veridica", service.AuthTicketTTL)
	}
}
