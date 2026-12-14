package lookup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNorliProvider_Lookup_Hit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		var body struct {
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		if got := body.Variables["isbn"]; got != "9788202893415" {
			t.Errorf("isbn variable = %q, want 9788202893415", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"products":{"items":[{
			"sku": "9788202893415",
			"name": "Med hjertet i hånden",
			"authors": [{"name": "Yvonne Andersen"}],
			"editionreleaseyear_value": "2026",
			"language_value": "Bokmål",
			"image": {"url": "https://example.com/cover.jpg"},
			"convert_product_page_attributes": [
				{"code": "publisher_name", "value": "Cappelen Damm"},
				{"code": "number_of_pages", "value": "253"}
			]
		}]}}}`))
	}))
	withBaseURL(t, &norliBaseURL, srv)

	b, err := NewNorliProvider().Lookup(context.Background(), "9788202893415")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.Title != "Med hjertet i hånden" || b.Author != "Yvonne Andersen" || b.Publisher != "Cappelen Damm" ||
		b.Year != 2026 || b.Pages != 253 || b.Language != "Bokmål" || b.CoverURL != "https://example.com/cover.jpg" {
		t.Fatalf("Lookup returned %+v, unexpected fields", b)
	}
}

func TestNorliProvider_Lookup_Miss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"products":{"total_count":0,"items":[]}}}`))
	}))
	withBaseURL(t, &norliBaseURL, srv)

	_, err := NewNorliProvider().Lookup(context.Background(), "9780000000002")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

func TestNorliProvider_Lookup_RejectsNonMatchingSKU(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"products":{"items":[{"sku":"9780000000000","name":"Some Unrelated Book"}]}}}`))
	}))
	withBaseURL(t, &norliBaseURL, srv)

	_, err := NewNorliProvider().Lookup(context.Background(), "9788202893415")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want ErrNotFound", err)
	}
}

func TestNorliProvider_Lookup_DropsPlaceholderCover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"products":{"items":[{
			"sku": "9788202893415", "name": "Bok",
			"image": {"url": "https://www.norli.no/media/catalog/product/placeholder/default/image.jpg"}
		}]}}}`))
	}))
	withBaseURL(t, &norliBaseURL, srv)

	b, err := NewNorliProvider().Lookup(context.Background(), "9788202893415")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if b.CoverURL != "" {
		t.Fatalf("CoverURL = %q, want empty for placeholder", b.CoverURL)
	}
}

func TestNorliProvider_Lookup_GraphQLError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[{"message":"Cannot query field \"foo\""}]}`))
	}))
	withBaseURL(t, &norliBaseURL, srv)

	_, err := NewNorliProvider().Lookup(context.Background(), "9788202893415")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup = %v, want a non-NotFound error", err)
	}
}
