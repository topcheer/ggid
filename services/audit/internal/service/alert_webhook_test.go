package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertWebhook_Post(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sig := r.Header.Get("X-GGID-Signature")
		if sig == "" {
			t.Error("should have signature header")
		}
		if !strings.HasPrefix(sig, "sha256=") {
			t.Error("signature should be sha256= prefixed")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	w := NewAlertWebhook(srv.URL, "test-secret")
	err := w.Post(context.Background(), []byte(`{"alert":"test"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	if w.GetSent() != 1 {
		t.Error("should have sent 1 webhook")
	}
}

func TestAlertWebhook_NoEndpoint(t *testing.T) {
	w := NewAlertWebhook("", "secret")
	err := w.Post(context.Background(), []byte("{}"))
	if err == nil {
		t.Error("should error with empty endpoint")
	}
}

func TestAlertWebhook_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	w := NewAlertWebhook(srv.URL, "secret")
	err := w.Post(context.Background(), []byte("{}"))
	if err == nil {
		t.Error("should error on 500")
	}
}

func TestAlertWebhook_SignConsistent(t *testing.T) {
	w := NewAlertWebhook("http://x", "secret")
	payload := []byte(`{"a":1}`)
	sig1 := w.Sign(payload)
	sig2 := w.Sign(payload)
	if sig1 != sig2 {
		t.Error("same payload should produce same signature")
	}
}

// (#547 B3b R316) dead-letter retention is capped: appending past
// maxDeadLettersPerWebhook keeps the MOST RECENT entries.
func TestAppendDeadLetter_CapKeepsRecent_R316(t *testing.T) {
	var entries []DeadLetterEntry
	for i := 0; i < maxDeadLettersPerWebhook+37; i++ {
		entries = appendDeadLetter(entries, DeadLetterEntry{Error: fmt.Sprintf("err-%d", i), Attempts: i})
	}
	if len(entries) != maxDeadLettersPerWebhook {
		t.Fatalf("retention cap broken: %d entries, want %d (#547 B3b R316)", len(entries), maxDeadLettersPerWebhook)
	}
	// Oldest 37 dropped -> first retained is err-37.
	if entries[0].Error != "err-37" {
		t.Fatalf("must keep the MOST RECENT entries, first=%q (#547 B3b R316)", entries[0].Error)
	}
	if entries[len(entries)-1].Error != fmt.Sprintf("err-%d", maxDeadLettersPerWebhook+36) {
		t.Fatal("newest entry must be last (#547 B3b R316)")
	}
}
