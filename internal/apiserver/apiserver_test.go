package apiserver_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/apiserver"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
)

// fakeResolver knows only the books in its map.
type fakeResolver map[string]*book.Book

func (f fakeResolver) Resolve(_ context.Context, isbn string) (*book.Book, error) {
	if b, ok := f[isbn]; ok {
		c := *b
		return &c, nil
	}
	return nil, lookup.ErrNotFound
}

const known = "9788202000001"

func newTestAPI(t *testing.T) (*api.Client, string) {
	t.Helper()
	srv := httptest.NewServer(apiserver.Handler(apiserver.Deps{
		Lookup: fakeResolver{known: {ISBN: known, Title: "Sult", Author: "Knut Hamsun", Source: "nb"}},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}))
	t.Cleanup(srv.Close)
	return api.NewClient(srv.URL), srv.URL
}

// The API is public: a plain GET with no Authorization header must work.
func TestLookupNeedsNoToken(t *testing.T) {
	_, base := newTestAPI(t)
	resp, err := http.Get(base + "/v1/lookup/" + known)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/lookup without token = %d, want 200", resp.StatusCode)
	}
}

func TestLookup(t *testing.T) {
	c, _ := newTestAPI(t)
	ctx := context.Background()

	b, err := c.Lookup(ctx, known)
	if err != nil || b.Title != "Sult" {
		t.Fatalf("Lookup(known) = %+v, %v", b, err)
	}
	if _, err := c.Lookup(ctx, "9780000000000"); !api.IsCode(err, api.CodeNotFound) {
		t.Errorf("Lookup(unknown) err = %v, want not_found", err)
	}
	if _, err := c.Lookup(ctx, "123"); !api.IsCode(err, api.CodeInvalidISBN) {
		t.Errorf("Lookup(bad) err = %v, want invalid_isbn", err)
	}
}

// The API is lookup-only: the old library/profile routes must be gone.
func TestNoLibraryRoutes(t *testing.T) {
	_, base := newTestAPI(t)
	for _, path := range []string{"/v1/library", "/v1/me"} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, resp.StatusCode)
		}
	}
}

// The cover endpoint is optional: without a fetcher wired in, it answers
// 404 so the web app falls back to its placeholder instead of failing.
func TestCoverEndpointWithoutFetcher(t *testing.T) {
	_, base := newTestAPI(t)
	resp, err := http.Get(base + "/v1/cover?url=https://example.com/x.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /v1/cover without a fetcher = %d, want 404", resp.StatusCode)
	}
}

type stubCovers struct{}

func (stubCovers) Fetch(_ context.Context, rawURL string) (*api.Image, error) {
	if rawURL == "https://example.com/x.png" {
		return &api.Image{ContentType: "image/png", Data: []byte("png")}, nil
	}
	return nil, lookup.ErrNotFound
}

func TestCoverEndpoint(t *testing.T) {
	srv := httptest.NewServer(apiserver.Handler(apiserver.Deps{
		Lookup: fakeResolver{},
		Covers: stubCovers{},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}))
	t.Cleanup(srv.Close)
	c := api.NewClient(srv.URL)

	img, err := c.Cover(context.Background(), "https://example.com/x.png")
	if err != nil {
		t.Fatalf("Cover: %v", err)
	}
	if img.ContentType != "image/png" || string(img.Data) != "png" {
		t.Errorf("Cover = %q, %q", img.ContentType, img.Data)
	}

	// A cover is worth caching, unlike every JSON answer this API gives.
	resp, err := http.Get(srv.URL + "/v1/cover?url=https://example.com/x.png")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); cc == "no-store" || cc == "" {
		t.Errorf("Cache-Control = %q, want a max-age", cc)
	}

	// A URL with no "url" parameter is a client mistake, not a miss.
	if _, err := c.Cover(context.Background(), ""); !api.IsCode(err, api.CodeInvalidURL) {
		t.Errorf("Cover(\"\") err = %v, want invalid_url", err)
	}
}
