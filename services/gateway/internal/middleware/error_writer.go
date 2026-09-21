package middleware

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
)

// ErrorResponse is the standard gateway error envelope.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody contains structured error details.
type ErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

// WriteError writes a standardized JSON error response.
// It extracts the request ID from context if available, generating one otherwise.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	requestID := ""
	if r != nil {
		// (#640 R48) read BOTH keys via GetRequestID: the mounted RequestID
		// middleware stores under RequestIDKey, so the old single-key read
		// minted a fresh UUID for every middleware-rejection body while the
		// X-Request-ID header carried the chain id - body/header ids never
		// matched, breaking error correlation (#460 family).
		requestID = GetRequestID(r.Context())
	}
	if requestID == "" {
		requestID = uuid.New().String()
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(ErrorResponse{
		Error: ErrorBody{
			Code:      code,
			Message:   message,
			RequestID: requestID,
		},
	})
}

// WriteErrorNoRequest writes a standardized error without a *http.Request.
// Use when the request is not available (e.g., in health check handlers).
func WriteErrorNoRequest(w http.ResponseWriter, status int, code, message string) {
	requestID := uuid.New().String()

	// (#427 R220) middleware rejections were invisible: no log line, and the
	// freshly generated request ID matched nothing. Log every rejection.
	slog.Warn("middleware rejection",
		"status", status, "code", code, "message", message, "request_id", requestID)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(ErrorResponse{
		Error: ErrorBody{
			Code:      code,
			Message:   message,
			RequestID: requestID,
		},
	})
}

// WriteErrorWithRequest is WriteErrorNoRequest for call sites that DO have
// the request: it reuses the RequestID middleware's X-Request-ID instead of
// minting an ID that exists nowhere else, so clients and logs correlate.
func WriteErrorWithRequest(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	// (#1012 R83) ctx first - the #640 R48 canon: the mounted RequestID
	// middleware stores the chain id under RequestIDKey and only echoes it
	// on the response header; it never rewrites r.Header. Reading the raw
	// request header first (the old shape) minted a fresh UUID for every
	// client that sent no X-Request-ID (curl default), and the Set below
	// then OVERWROTE the chain id the middleware had already placed on the
	// response header - log/header/body carried three different ids.
	requestID := GetRequestID(r.Context())
	if requestID == "" {
		requestID = r.Header.Get("X-Request-ID")
	}
	if requestID == "" {
		requestID = uuid.New().String()
	}

	slog.Warn("middleware rejection",
		"status", status, "code", code, "message", message,
		"request_id", requestID, "path", r.URL.Path, "method", r.Method)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(ErrorResponse{
		Error: ErrorBody{
			Code:      code,
			Message:   message,
			RequestID: requestID,
		},
	})
}
