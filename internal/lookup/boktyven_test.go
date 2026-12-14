package lookup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBoktyvenProvider_Lookup_Hit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("q"); got != "9788203456657" {
			t.Errorf("q = %q, want 9788203456657", got)
		}
		if got := r.Header.Get("X-Access-Token"); got != "test-token" {
			t.Errorf("X-Access-Token = %q, want test-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": [{
			"isbn": "9788203456657",
			"title": "Øyeblikkets tyranni",
			"author": "Thomas Hylland Eriksen",
			"publisher": "Aschehoug",
			"publicationYear": 2025,
			"language": "Norsk, Bokmål",
			"coverUrl": "https://example.com/cover.jpg",
			"url": "https://boktyven.no/produkter/boker/x",
			"reviews": [],
			"prices": [{"store": "NORLI", "price": 208, "currency": "NOK"}]
		}]}`))
	}))
	withBaseURL(t, &boktyvenBaseURL, srv)

	b, err := NewBoktyvenProvider("test-token").Lookup(context.Background(), "9788203456657")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Øyeblikkets tyranni" || b.Author != "Thomas Hylland Eriksen" || b.Publisher != "Aschehoug" ||
		b.Year != 2025 || b.Language != "Norsk, Bokmål" || b.CoverURL != "https://example.com/cover.jpg" {
		t.Fatalf("Lookup returned %+v, unexpected fields", b)
	}
}

func TestBoktyvenProvider_Lookup_Miss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": []}`))
	}))
	withBaseURL(t, &boktyvenBaseURL, srv)

	_, err := NewBoktyvenProvider("t").Lookup(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// q also matches titles and authors, so a result with another ISBN must not
// be trusted.
func TestBoktyvenProvider_Lookup_RejectsNonMatchingItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": [{"isbn": "9780000000000", "title": "Some Unrelated Book", "author": "Someone Else"}]}`))
	}))
	withBaseURL(t, &boktyvenBaseURL, srv)

	_, err := NewBoktyvenProvider("t").Lookup(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// A bad token (401) or a used-up quota (429) is an error, not a clean miss.
func TestBoktyvenProvider_Lookup_HTTPError(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		withBaseURL(t, &boktyvenBaseURL, srv)

		_, err := NewBoktyvenProvider("t").Lookup(context.Background(), "9788203456657")
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("status %d: Lookup = %v, want a non-ErrNotFound error", status, err)
		}
	}
}
