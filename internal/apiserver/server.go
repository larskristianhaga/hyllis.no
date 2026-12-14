// Package apiserver is hyllis' ISBN lookup API. It is the only part of the
// system that talks to Redis and the external ISBN providers (Google Books,
// Open Library, NB, bibliotekenes.no). It owns no user data and never
// touches Postgres: the bookshelf itself lives in the web app
// (internal/webapp + internal/shelf), which calls this API through the
// client in internal/api only when it needs to resolve an unknown ISBN.
//
// Every /v1 route requires "Authorization: Bearer <Supabase access token>".
// The token is verified here, independently of whichever client sent it, so
// the API can't be used as an anonymous proxy to the providers.
package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
)

// TokenVerifier validates a Supabase access token. *auth.Verifier
// implements it.
type TokenVerifier interface {
	Verify(token string) (auth.Claims, error)
}

// Resolver resolves an ISBN to book metadata. *lookup.Service implements it.
type Resolver interface {
	Resolve(ctx context.Context, isbn string) (*book.Book, error)
}

// Deps are the API's backing services.
type Deps struct {
	Lookup   Resolver
	Verifier TokenVerifier
	Log      *slog.Logger
}

// maxBodyBytes bounds request bodies. No route takes one today.
const maxBodyBytes = 64 << 10

// Handler returns the API's routes.
func Handler(d Deps) http.Handler {
	authed := requireBearer(d.Verifier)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /v1/lookup/{isbn}", authed(lookupISBN(d.Lookup, d.Log)))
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
// Library / NB / bibliotekenes.no chain (internal/lookup) without saving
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

// requireBearer verifies the Bearer access token on every request it wraps.
func requireBearer(v TokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				writeError(w, http.StatusUnauthorized, api.CodeUnauthorized, "missing bearer token")
				return
			}
			claims, err := v.Verify(token)
			if err != nil || claims.UserID() == "" {
				writeError(w, http.StatusUnauthorized, api.CodeUnauthorized, "invalid or expired token")
				return
			}
			next.ServeHTTP(w, r)
		})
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
