package middleware

import "time"

// AuditEvent represents a single request audit log entry.
//
// (#752 R493) The never-mounted AuditMiddleware/AuditLogger machinery and
// the NATSAuditPublisher were removed as dead code (zero production mounts;
// tests pinning their behavior were removed with them). These two types are
// retained because ProtectedAppRouter.auditPub references them - that leg
// is itself dormant (SetAuditPublisher has no callers; the nil-guarded
// Publish at protected_app_router.go:555 never fires in production).
type AuditEvent struct {
	Timestamp  time.Time `json:"timestamp"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	StatusCode int       `json:"status_code"`
	LatencyMs  float64   `json:"latency_ms"`
	TenantID   string    `json:"tenant_id,omitempty"`
	UserID     string    `json:"user_id,omitempty"`
	ClientIP   string    `json:"client_ip"`
	UserAgent  string    `json:"user_agent,omitempty"`
	RequestID  string    `json:"request_id,omitempty"`
	BytesSent  int64     `json:"bytes_sent"`
}

// AuditPublisher publishes audit events to an external system (e.g. NATS).
// Implementations must be safe for concurrent use.
type AuditPublisher interface {
	Publish(event *AuditEvent) error
}
