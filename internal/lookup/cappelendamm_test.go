package lookup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCappelenDammProvider_Lookup_Hit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/multi-search" {
			t.Errorf("request = %s %s, want POST /multi-search", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+cappelenDammSearchKey {
			t.Errorf("Authorization = %q", got)
		}
		var body struct {
			Queries []struct {
				IndexUID string `json:"indexUid"`
				Q        string `json:"q"`
			} `json:"queries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Queries) != 1 ||
			body.Queries[0].IndexUID != "items" || body.Queries[0].Q != "9788202893415" {
			t.Errorf("body = %+v (err %v), want one items query for the isbn", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": [{"hits": [{
			"sku": "9788202893415",
			"name": "Med hjertet i hånden",
			"itemType": "book",
			"images": [{"url": "https://example.com/cover.jpeg"}],
			"itemDetails": {
				"title": "Med hjertet i hånden",
				"authors": [{"name": "Yvonne Andersen"}],
				"publisher": "Cappelen Damm",
				"language": "Bokmål",
				"publicationDate": "2026-08-28T00:00:00.000Z",
				"numberOfPages": 256
			}
		}]}]}`))
	}))
	withBaseURL(t, &cappelenDammBaseURL, srv)

	b, err := NewCappelenDammProvider().Lookup(context.Background(), "9788202893415")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Med hjertet i hånden" || b.Author != "Yvonne Andersen" || b.Publisher != "Cappelen Damm" ||
		b.Year != 2026 || b.Pages != 256 || b.Language != "Bokmål" || b.CoverURL != "https://example.com/cover.jpeg" {
		t.Fatalf("Lookup returned %+v, unexpected fields", b)
	}
}

func TestCappelenDammProvider_Lookup_Miss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": [{"hits": []}]}`))
	}))
	withBaseURL(t, &cappelenDammBaseURL, srv)

	_, err := NewCappelenDammProvider().Lookup(context.Background(), "0000000000000")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

// TestCappelenDammProvider_Lookup_RejectsNearMatches: the search is fuzzy,
// so a near-identical ISBN, or a non-book item with ours, must not count.
func TestCappelenDammProvider_Lookup_RejectsNearMatches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results": [{"hits": [
			{"sku": "9788202834159", "name": "Some Other Book", "itemType": "book"},
			{"sku": "9788202893415", "name": "A Bundle", "itemType": "productBundle"}
		]}]}`))
	}))
	withBaseURL(t, &cappelenDammBaseURL, srv)

	_, err := NewCappelenDammProvider().Lookup(context.Background(), "9788202893415")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

func TestCappelenDammProvider_Lookup_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	withBaseURL(t, &cappelenDammBaseURL, srv)

	_, err := NewCappelenDammProvider().Lookup(context.Background(), "9788202893415")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want a non-ErrNotFound error", err)
	}
}
