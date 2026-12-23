package service

import (
	"testing"

	"github.com/ggid/ggid/services/audit/internal/domain"
)

// An audit event's address must be something the inet column accepts: an event
// that carries anything else is refused by the database and lost.
func TestObfuscateEventPIIAddressIsStorable(t *testing.T) {
	tests := []struct {
		name  string
		given string
		want  string
	}{
		{"IPv4", "203.0.113.77", "203.0.0.0"},
		{"IPv4 with a port", "203.0.113.77:443", "203.0.0.0"},
		{"IPv6", "2001:db8:1234:5678:9abc:def0:1234:5678", "2001:db8:1234:5678::"},
		{"what is not an address", "unknown", ""},
		{"none", "", ""},
	}
	for _, tt := range tests {
		e := &domain.AuditEvent{
			ActorName:    "189.123.45.67",
			ResourceName: "user@example.com",
			IPAddress:    tt.given,
			Metadata:     map[string]any{"note": "from 198.51.100.9"},
		}
		ObfuscateEventPII(e)
		if e.IPAddress != tt.want {
			t.Errorf("%s: address %q became %q, want %q", tt.name, tt.given, e.IPAddress, tt.want)
		}
		if e.ActorName != "189.123.x.x" {
			t.Errorf("%s: the name on the event is no longer masked: %q", tt.name, e.ActorName)
		}
		if e.ResourceName != "u***@e***.com" {
			t.Errorf("%s: the resource name on the event is no longer masked: %q", tt.name, e.ResourceName)
		}
		if got := e.Metadata["note"]; got != "from 198.51.x.x" {
			t.Errorf("%s: the metadata on the event is no longer masked: %v", tt.name, got)
		}
	}
}
