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
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
)

// Resolver resolves an ISBN to book metadata. *lookup.Service implements it.
type Resolver interface {
	Resolve(ctx context.Context, isbn string) (*book.Book, error)
}

// Deps are the API's backing services.
type Deps struct {
	Lookup Resolver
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
