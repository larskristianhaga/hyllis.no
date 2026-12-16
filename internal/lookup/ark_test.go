package lookup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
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

// The fields that make a shelf drawable: the binding, the back cover and
// the category tree. The payload mirrors a real Ark response for a crime
// novel, including the duplicate paths and arbitrary group order it
// actually returns.
func TestArkProvider_Lookup_ShelfFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {
			"results": [{
				"value": "Rødstrupe",
				"data": {
					"id": "9788203462276",
					"authors": ["Jo Nesbø"],
					"publisher": "Aschehoug",
					"languages": ["Norsk, Bokmål"],
					"image_url": "https://example.com/default-aaaa.jpg",
					"images": [
						"https://example.com/default-aaaa.jpg",
						"https://example.com/backcover-bbbb.jpg"
					],
					"formats": ["Pocket"],
					"groups": [
						{"display_name": "Thrillere", "path": "/maintree/tb/tF/mks"},
						{"display_name": "Krimbøker", "path": "/maintree/tb/tF/mks"},
						{"display_name": "Bøker", "path": "/maintree"},
						{"display_name": "Krimbøker og spenning", "path": "/maintree/tb/tF"},
						{"display_name": "Skjønnlitteratur", "path": "/maintree/tb"}
					],
					"type_of_product": "book"
				}
			}],
			"facets": []
		}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	b, err := NewArkProvider().Lookup(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Format != book.FormatPocket {
		t.Errorf("Format = %q, want %q", b.Format, book.FormatPocket)
	}
	if b.CoverURL != "https://example.com/default-aaaa.jpg" {
		t.Errorf("CoverURL = %q", b.CoverURL)
	}
	if b.BackCoverURL != "https://example.com/backcover-bbbb.jpg" {
		t.Errorf("BackCoverURL = %q", b.BackCoverURL)
	}
	// Broadest first, the root dropped, and ties at the same depth sorted
	// so the result doesn't depend on Ark's own ordering.
	want := []string{"Skjønnlitteratur", "Krimbøker og spenning", "Krimbøker", "Thrillere"}
	if !slices.Equal(b.Categories, want) {
		t.Errorf("Categories = %v, want %v", b.Categories, want)
	}
}

// An e-book has an ISBN and a page count but no spine, so it must not come
// back with a binding; the rest of its metadata is still fine to use.
func TestArkProvider_Lookup_DownloadableHasNoFormat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response": {
			"results": [{
				"value": "En nedlastbar bok",
				"data": {
					"id": "9788203462277",
					"authors": ["Forfatter"],
					"formats": ["E-Bok (EPUB), nedlastbar"],
					"images": ["https://example.com/default-cccc.jpg"],
					"type_of_product": "book"
				}
			}],
			"facets": []
		}}`))
	}))
	withBaseURL(t, &arkBaseURL, srv)

	b, err := NewArkProvider().Lookup(context.Background(), "9788203462277")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Format != "" {
		t.Errorf("Format = %q, want empty for a downloadable", b.Format)
	}
	if b.BackCoverURL != "" {
		t.Errorf("BackCoverURL = %q, want empty when there is no back cover", b.BackCoverURL)
	}
	if b.Title != "En nedlastbar bok" {
		t.Errorf("Title = %q", b.Title)
	}
}
