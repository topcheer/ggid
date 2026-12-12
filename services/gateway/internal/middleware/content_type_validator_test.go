package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContentTypeValidator_PostWithoutContentType(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next should not be called")
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "")
	req.ContentLength = 15
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "invalid_argument") {
		t.Errorf("expected invalid_argument code (#443), got: %s", rr.Body.String())
	}
}

func TestContentTypeValidator_PostWithWrongContentType(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next should not be called")
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.ContentLength = 15
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "invalid_argument") {
		t.Errorf("expected invalid_argument code (#443), got: %s", rr.Body.String())
	}
}

func TestContentTypeValidator_PostWithJSONPasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusCreated)
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 15
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("next should be called for valid JSON")
	}
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", rr.Code)
	}
}

func TestContentTypeValidator_PostJSONWithCharsetPasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.ContentLength = 15
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("next should be called for application/json; charset=utf-8")
	}
}

func TestContentTypeValidator_GetPassesWithoutContentType(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := ContentTypeValidator(next)

	// GET requests should not require Content-Type
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("GET should not require Content-Type")
	}
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
}

func TestContentTypeValidator_PostWithEmptyBodyPasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := ContentTypeValidator(next)

	// POST with no body should pass
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", nil)
	req.ContentLength = 0
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("POST with empty body should not require Content-Type")
	}
}

func TestContentTypeValidator_PutWithJSONPasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/users/123", strings.NewReader(`{"name":"upd"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 14
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("PUT with JSON should pass")
	}
}

func TestContentTypeValidator_PatchWithJSONPasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/users/123", strings.NewReader(`{"active":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 17
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called {
		t.Fatal("PATCH with JSON should pass")
	}
}

// (#162 R65) chunked bodies (ContentLength == -1) used to bypass content-type
// validation entirely - the '> 0' gate treated "unknown length" as "no body".
func TestContentTypeValidator_ChunkedBodyValidated(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next should not be called for wrong content type")
	})
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.ContentLength = -1 // chunked transfer encoding
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for chunked body with wrong content type, got %d", rr.Code)
	}
}

// (#162 R65) chunked with a VALID content type must still pass through.
func TestContentTypeValidator_ChunkedBodyValidTypePasses(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	mw := ContentTypeValidator(next)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(`{"name":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called || rr.Code != http.StatusOK {
		t.Fatalf("expected pass-through, called=%v code=%d", called, rr.Code)
	}
}

// (#162 R65) the multipart-ONLY avatar upload route was 415-dead through the
// gateway; multipart/form-data is now whitelisted on the known upload routes.
func TestContentTypeValidator_MultipartAvatarWhitelisted(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	mw := ContentTypeValidator(next)

	body := "--BOUNDARY\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.png\"\r\n\r\nx\r\n--BOUNDARY--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users/0b9c4d68-63f5-46f6-819f-6dc48a9e2a2e/avatar", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=BOUNDARY")
	req.ContentLength = int64(len(body))
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if !called || rr.Code != http.StatusOK {
		t.Fatalf("expected avatar multipart pass-through, called=%v code=%d", called, rr.Code)
	}
}

// (#162 R65) multipart on a NON-upload route is still rejected.
func TestContentTypeValidator_MultipartNonUploadRejected(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next should not be called")
	})
	mw := ContentTypeValidator(next)

	body := "--B\r\n\r\nx\r\n--B--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=B")
	req.ContentLength = int64(len(body))
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for multipart on non-upload route, got %d", rr.Code)
	}
}

// Sign in with Apple answers an authorisation with a form POST to the social
// callback: before this allowance the callback was 415-dead through the
// gateway. Only that route takes a form; everywhere else under /api/v1 a
// body must still be JSON.
func TestContentTypeValidator_SocialCallbackTakesAFormPost(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		contentType string
		want        int
	}{
		{"apple callback form", "/api/v1/auth/social/apple/callback", "application/x-www-form-urlencoded", http.StatusOK},
		{"apple callback form with charset", "/api/v1/auth/social/apple/callback", "application/x-www-form-urlencoded; charset=utf-8", http.StatusOK},
		{"callback json is not a form", "/api/v1/auth/social/apple/callback", "application/json", http.StatusUnsupportedMediaType},
		{"callback multipart is not a form", "/api/v1/auth/social/apple/callback", "multipart/form-data; boundary=x", http.StatusUnsupportedMediaType},
		{"account choice takes json only", "/api/v1/auth/social/provision", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"sign-in start is not a callback", "/api/v1/auth/social/apple", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"callback outside social", "/api/v1/auth/apple/callback", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"ordinary api route", "/api/v1/auth/verify", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
			mw := ContentTypeValidator(next)

			req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader("code=c&state=s"))
			req.Header.Set("Content-Type", c.contentType)
			rr := httptest.NewRecorder()
			mw.ServeHTTP(rr, req)

			if rr.Code != c.want || called != (c.want == http.StatusOK) {
				t.Fatalf("got %d (handler called: %v), want %d", rr.Code, called, c.want)
			}
		})
	}
}
