package apiserver_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/apiserver"
	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
)

// fakeVerifier accepts "token-<user>" as a valid token for <user>.
type fakeVerifier struct{}

func (fakeVerifier) Verify(token string) (auth.Claims, error) {
	id, ok := strings.CutPrefix(token, "token-")
	if !ok {
		return auth.Claims{}, errors.New("bad token")
	}
	return auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id}, Email: id + "@example.com"}, nil
}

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
		Lookup:   fakeResolver{known: {ISBN: known, Title: "Sult", Author: "Knut Hamsun", Source: "nb"}},
		Verifier: fakeVerifier{},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}))
	t.Cleanup(srv.Close)
	return api.NewClient(srv.URL), srv.URL
}

func TestRequiresBearerToken(t *testing.T) {
	c, _ := newTestAPI(t)
	for _, tok := range []string{"", "garbage"} {
		_, err := c.Lookup(context.Background(), tok, known)
		var apiErr *api.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Errorf("token %q: err = %v, want 401", tok, err)
		}
	}
}

func TestLookup(t *testing.T) {
	c, _ := newTestAPI(t)
	ctx := context.Background()

	b, err := c.Lookup(ctx, "token-alice", known)
	if err != nil || b.Title != "Sult" {
		t.Fatalf("Lookup(known) = %+v, %v", b, err)
	}
	if _, err := c.Lookup(ctx, "token-alice", "9780000000000"); !api.IsCode(err, api.CodeNotFound) {
		t.Errorf("Lookup(unknown) err = %v, want not_found", err)
	}
	if _, err := c.Lookup(ctx, "token-alice", "123"); !api.IsCode(err, api.CodeInvalidISBN) {
		t.Errorf("Lookup(bad) err = %v, want invalid_isbn", err)
	}
}

// The API is lookup-only: the old library/profile routes must be gone.
func TestNoLibraryRoutes(t *testing.T) {
	_, base := newTestAPI(t)
	for _, path := range []string{"/v1/library", "/v1/me"} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer token-alice")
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
