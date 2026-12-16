// Package apiserver is hyllis' ISBN lookup API. It is the only part of the
// system that talks to Redis and the external ISBN providers (Google Books,
// Open Library, NB, bibliotekenes.no, Norli, ARK, Platekompaniet, Boktyven, Cappelen Damm). It owns no user data and never
// touches Postgres: the bookshelf itself lives in the web app
// (internal/webapp + internal/shelf), which calls this API through the
// client in internal/api only when it needs to resolve an unknown ISBN.
//
// The API is public: anyone can call it without logging in. The web app
// reaches it privately over Flycast; everyone else uses its public address.
package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/cover"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
)

// Resolver resolves an ISBN to book metadata. *lookup.Service implements it.
type Resolver interface {
	Resolve(ctx context.Context, isbn string) (*book.Book, error)
}

// CoverFetcher fetches a book cover from the provider that hosts it.
// *cover.Proxy implements it.
type CoverFetcher interface {
	Fetch(ctx context.Context, rawURL string) (*api.Image, error)
}

// Deps are the API's backing services. Covers is optional: without it the
// cover endpoint answers 404 and the web app falls back to its
// placeholder.
type Deps struct {
	Lookup Resolver
	Covers CoverFetcher
	Log    *slog.Logger
}

// maxBodyBytes bounds request bodies. No route takes one today.
const maxBodyBytes = 64 << 10

// Handler returns the API's routes.
func Handler(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /v1/lookup/{isbn}", lookupISBN(d.Lookup, d.Log))
	mux.Handle("GET /v1/cover", fetchCover(d.Covers, d.Log))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, api.CodeNotFound, "no such endpoint")
	})

	return jsonHeaders(mux)
}

// New builds an *http.Server for the API listening on addr.
func New(addr string, d Deps) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           Handler(d),
		ReadHeaderTimeout: 5 * time.Second,
	}
}

// lookupISBN resolves an ISBN via the Redis cache → Google Books / Open
// Library / NB / bibliotekenes.no / Norli / ARK / Platekompaniet / Boktyven / Cappelen Damm chain (internal/lookup) without saving
// anything.
func lookupISBN(resolver Resolver, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		isbn := r.PathValue("isbn")
		if !book.ValidEAN13(isbn) {
			writeError(w, http.StatusBadRequest, api.CodeInvalidISBN, "isbn must be 13 digits")
			return
		}
		b, err := resolver.Resolve(r.Context(), isbn)
		if errors.Is(err, lookup.ErrNotFound) {
			writeError(w, http.StatusNotFound, api.CodeNotFound, "no provider knows this isbn")
			return
		}
		if err != nil {
			log.Error("api: lookup isbn failed", "isbn", isbn, "error", err)
			writeError(w, http.StatusInternalServerError, api.CodeInternal, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, b)
	}
}

// coverMaxAge is how long a fetched cover may be reused by whoever asked
// for it. A provider's cover URL names one image, so it is safe to hold on
// to for a long time.
const coverMaxAge = 30 * 24 * time.Hour

// fetchCover relays a cover image from the provider hosting it, so that
// browsers never connect to the bookshops themselves (see internal/cover).
// The URL comes in as the "url" query parameter; everything about what is
// safe to fetch and to hand back is decided in internal/cover, not here.
func fetchCover(covers CoverFetcher, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if covers == nil {
			writeError(w, http.StatusNotFound, api.CodeNotFound, "cover proxy not configured")
			return
		}
		raw := r.URL.Query().Get("url")
		if raw == "" {
			writeError(w, http.StatusBadRequest, api.CodeInvalidURL, "url is required")
			return
		}

		img, err := covers.Fetch(r.Context(), raw)
		switch {
		case errors.Is(err, cover.ErrInvalidURL):
			writeError(w, http.StatusBadRequest, api.CodeInvalidURL, "that url cannot be fetched")
			return
		case errors.Is(err, cover.ErrNotFound):
			writeError(w, http.StatusNotFound, api.CodeNotFound, "no image at that url")
			return
		case err != nil:
			log.Error("api: fetch cover failed", "error", err)
			writeError(w, http.StatusBadGateway, api.CodeInternal, "could not fetch the image")
			return
		}

		h := w.Header()
		h.Set("Content-Type", img.ContentType)
		h.Set("Content-Length", strconv.Itoa(len(img.Data)))
		// Overrides jsonHeaders' no-store: this one is worth caching.
		h.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(coverMaxAge.Seconds())))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(img.Data)
	}
}

func jsonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.Error{Code: code, Message: msg})
}
