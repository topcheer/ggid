package server

import (
	"log/slog"
	"net/http"
)

// POST /api/v1/auth/detect-password-spray
//
// (#sa-199 R268) Honest-501 conversion (matches the #53 stub family): the
// previous implementation returned a fabricated detection verdict. Its only
// data source was this endpoint's own in-memory "spray-check" self-probe
// entries, which the analysis loop then explicitly excluded - so
// is_detected could never become true, and the "confidence" score was
// theater over an always-empty result set. Real spray detection requires a
// failed-login telemetry feed that does not exist yet; returning 501 keeps
// clients from trusting a green light that was hard-coded off.
func (h *Handler) handleDetectPasswordSpray(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	slog.Warn("password spray detection requested but failed-login telemetry feed is not wired")
	writeError(w, http.StatusNotImplemented, "password spray detection is not implemented: no failed-login telemetry feed")
}
