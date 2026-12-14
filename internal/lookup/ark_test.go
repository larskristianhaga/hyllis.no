package lookup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArkProvider_Lookup_Hit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/9788202893415" {
			t.Errorf("path = %q, want /9788202893415", r.URL.Path)
		}
		if got := r.URL.Query().Get("key"); got != arkSearchKey {
			t.Errorf("key = %q, want %q", got, arkSearchKey)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {
			"results": [{
				"value": "Med hjertet i hånden",
				"data": {
					"id": "9788202893415",
					"authors": ["Yvonne Andersen"],
					"publisher": "Cappelen Damm",
					"languages": ["Norsk, Bokmål"],
					"image_url": "https://example.com/cover.jpg",
					"type_of_product": "book"
				}
			}],
			"facets": [
				{"name": "languages", "options": [{"value": "Norsk, Bokmål"}]},
				{"name": "publish_year", "options": [{"value": "2026"}]}
			]
		}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	b, err := NewArkProvider().Lookup(context.Background(), "9788202893415")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Med hjertet i hånden" || b.Author != "Yvonne Andersen" || b.Publisher != "Cappelen Damm" ||
		b.Year != 2026 || b.Language != "Norsk, Bokmål" || b.CoverURL != "https://example.com/cover.jpg" {
		t.Fatalf("Lookup returned %+v, unexpected fields", b)
	}
}

func TestArkProvider_Lookup_Miss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {"results": [], "facets": []}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	_, err := NewArkProvider().Lookup(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// TestArkProvider_Lookup_RejectsNonMatchingItem: the search is free text, so
// a product with another id must not be trusted.
func TestArkProvider_Lookup_RejectsNonMatchingItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {"results": [
			{"value": "Some Unrelated Book", "data": {"id": "9780000000000", "authors": ["Someone Else"]}}
		]}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	_, err := NewArkProvider().Lookup(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// TestArkProvider_Lookup_IgnoresYearFacetForSeveralResults: the
// publish_year facet aggregates every result, so it can't be attributed to
// our book when there is more than one.
func TestArkProvider_Lookup_IgnoresYearFacetForSeveralResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {
			"results": [
				{"value": "Other", "data": {"id": "9780000000000"}},
				{"value": "Ours", "data": {"id": "9788202893415"}}
			],
			"facets": [{"name": "publish_year", "options": [{"value": "2019"}]}]
		}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	b, err := NewArkProvider().Lookup(context.Background(), "9788202893415")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Ours" || b.Year != 0 {
		t.Fatalf("Lookup returned %+v, want title Ours and no year", b)
	}
}

func TestArkProvider_Lookup_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	withBaseURL(t, &arkBaseURL, srv)

	_, err := NewArkProvider().Lookup(context.Background(), "9788202893415")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want a non-ErrNotFound error", err)
	}
}
