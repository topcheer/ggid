package middleware

import (
	"mime"
	"net/http"
	"strings"
)

// isContentTypeAllowed checks whether the parsed media type is in the allowed set.
func isContentTypeAllowed(ct string, allowed ...string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	for _, a := range allowed {
		if mediaType == a {
			return true
		}
	}
	return false
}

// isMultipartUploadRoute reports whether the path is a known file-upload
// endpoint whose handler legitimately expects multipart/form-data (#162
// R65): the avatar upload is multipart-ONLY through identity, and the CSV
// import endpoints accept a multipart upload variant.
func isMultipartUploadRoute(path string) bool {
	if strings.HasPrefix(path, "/api/v1/users/import") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/identity/users/import-async") {
		return true
	}
	return strings.HasPrefix(path, "/api/v1/users/") && strings.HasSuffix(path, "/avatar")
}

// isFormCallbackRoute reports whether the path is a social sign-in callback:
// the one place under /api/v1 where an identity provider - not a client -
// posts an HTML form to the API. A provider asked for response_mode=form_post
// (Sign in with Apple) returns code, state and the first-authorisation name
// and email in the body of a POST.
func isFormCallbackRoute(path string) bool {
	return strings.HasPrefix(path, "/api/v1/auth/social/") && strings.HasSuffix(path, "/callback")
}

// ContentTypeValidator enforces Content-Type header on POST/PUT/PATCH requests.
// It returns 400 Bad Request if a write-method request is missing or has a
// non-JSON content type when the body is non-empty.
func ContentTypeValidator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only validate write methods with a body
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			// (#162 R65) ContentLength == -1 means a chunked body is present;
			// the old '> 0' gate let chunked requests bypass validation
			// entirely regardless of their Content-Type.
			if r.ContentLength != 0 {
				ct := r.Header.Get("Content-Type")
				if ct == "" {
					WriteErrorWithRequest(w, r, http.StatusBadRequest, "invalid_argument",
						"Content-Type header is required for write requests")
					return
				}
				// (#162 R65) known file-upload routes are allowed multipart.
				if isMultipartUploadRoute(r.URL.Path) && strings.HasPrefix(ct, "multipart/form-data") {
					next.ServeHTTP(w, r)
					return
				}
				// OAuth endpoints accept application/x-www-form-urlencoded (RFC 6749)
				if isFormCallbackRoute(r.URL.Path) {
					if !isContentTypeAllowed(ct, "application/x-www-form-urlencoded") {
						WriteErrorWithRequest(w, r, http.StatusUnsupportedMediaType, "invalid_argument",
							"Content-Type must be application/x-www-form-urlencoded, got: "+ct)
						return
					}
				} else if strings.HasPrefix(r.URL.Path, "/oauth/") || strings.HasPrefix(r.URL.Path, "/api/v1/oauth/") {
					if !isContentTypeAllowed(ct, "application/x-www-form-urlencoded", "application/json") {
						WriteErrorWithRequest(w, r, http.StatusUnsupportedMediaType, "invalid_argument",
							"Content-Type must be application/x-www-form-urlencoded or application/json, got: "+ct)
						return
					}
				} else if strings.HasPrefix(r.URL.Path, "/scim/") {
					// SCIM endpoints accept application/scim+json (RFC 7644 Section 3.1)
					if !isContentTypeAllowed(ct, "application/scim+json", "application/json") {
						WriteErrorWithRequest(w, r, http.StatusUnsupportedMediaType, "invalid_argument",
							"Content-Type must be application/scim+json or application/json, got: "+ct)
						return
					}
				} else {
					// Accept application/json and variants like application/json; charset=utf-8
					if !isContentTypeAllowed(ct, "application/json") {
						WriteErrorWithRequest(w, r, http.StatusUnsupportedMediaType, "invalid_argument",
							"Content-Type must be application/json, got: "+ct)
						return
					}
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
