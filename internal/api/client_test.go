package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWarmCallsHealthWithoutToken(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	if err := NewClient(srv.URL + "/").Warm(context.Background()); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	if gotPath != "/health" {
		t.Errorf("path = %q, want /health", gotPath)
	}
	if gotAuth != "" {
		t.Errorf("Warm must not send a token, got %q", gotAuth)
	}
}

func TestWarmReportsBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if err := NewClient(srv.URL).Warm(context.Background()); err == nil {
		t.Fatal("Warm should fail on 503")
	}
}
