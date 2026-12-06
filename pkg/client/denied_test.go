package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeniedDecision(t *testing.T) {
	denied := &HTTPError{Status: http.StatusTooManyRequests, Remaining: 0, Limit: 5, ResetAtUnixMs: 42, RetryAfterMs: 1000}
	resp, ok := DeniedDecision(fmt.Errorf("wrapped: %w", denied))
	if !ok {
		t.Fatal("wrapped 429 must be recognized as a denial")
	}
	if resp.Allowed || resp.Limit != 5 || resp.RetryAfterMs != 1000 || resp.ResetAtUnixMs != 42 {
		t.Fatalf("decision=%+v", resp)
	}
	for _, err := range []error{
		nil,
		errors.New("dial tcp: connection refused"),
		&HTTPError{Status: http.StatusInternalServerError},
		&HTTPError{Status: http.StatusUnauthorized},
	} {
		if _, ok := DeniedDecision(err); ok {
			t.Fatalf("%v must not be classified as a denial", err)
		}
	}
}

func TestHTTPClient_DenialIsRecognizedEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"allowed":false,"remaining":0,"limit":2,"reset_at_unix_ms":9,"retry_after_ms":2500}`))
	}))
	defer srv.Close()
	_, err := NewHTTPClient(srv.URL).Check(context.Background(), CheckRequest{Key: "k"})
	resp, ok := DeniedDecision(err)
	if !ok {
		t.Fatalf("429 not recognized: %v", err)
	}
	if resp.Limit != 2 || resp.RetryAfterMs != 3000 {
		t.Fatalf("decision=%+v (Retry-After header should win: 3000ms)", resp)
	}
}
