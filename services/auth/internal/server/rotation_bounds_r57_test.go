package server

// (#668 R57) rotation policy bounds enforced.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRotationSchedule_Bounds(t *testing.T) {
	h := &Handler{}
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/credentials/rotation/00000000-0000-0000-0000-000000000000/schedule", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.handleRotationSchedule(w, req)
		return w.Code
	}
	if c := post(`{"interval_days":0}`); c != http.StatusBadRequest {
		t.Fatalf("zero interval must 400, got %d", c)
	}
	if c := post(`{"interval_days":-30}`); c != http.StatusBadRequest {
		t.Fatalf("negative interval must 400, got %d", c)
	}
	if c := post(`{"interval_days":90,"notify_before_days":180}`); c != http.StatusBadRequest {
		t.Fatalf("notify beyond interval must 400, got %d", c)
	}
}
