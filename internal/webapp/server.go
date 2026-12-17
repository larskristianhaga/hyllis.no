// Package webapp is hyllis' web app service: server-rendered HTML + HTMX
// pages, static assets, the Supabase login/register/logout flow, and the
// user's own bookshelf. It reads and writes the bookshelf directly in
// Postgres through internal/shelf. The only thing it delegates is resolving
// an unknown ISBN, which goes to the lookup API (internal/apiserver) through
// LookupAPI, authenticated with the logged-in user's Supabase access token.
// It needs no Redis or ISBN provider credentials.
package webapp

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/web"
)

// New builds an *http.Server listening on addr with all routes registered.
// shelfSvc backs every bookshelf page, lookupAPI resolves scanned ISBNs, and
// verifier/authClient drive the Supabase Auth session: verifier validates
// access tokens (see auth.Middleware), authClient issues/refreshes/revokes
// them and backs the login/register/logout handlers.
func New(addr string, render *web.Renderer, shelfSvc *shelf.Service, lookupAPI LookupAPI, verifier *auth.Verifier, authClient *auth.Client, admins Admins, log *slog.Logger) *http.Server {
	h := newHandlers(render, shelfSvc, lookupAPI, authClient, admins, log)
	requireAuth := auth.Middleware(verifier, authClient)
	optionalAuth := auth.Optional(verifier, authClient)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", healthHandler)

	mux.Handle("GET /static/", staticCache(http.StripPrefix("/static/", http.FileServerFS(render.StaticFS()))))

	// Public pages. They still pick up a valid session when there is one,
	// so the layout shows the right nav and / can show the visitor's own
	// recently added books.
	//
	// "GET /{$}" is the root and only the root. A plain "GET /" would also
	// match every unrouted path, so a typo answered 200 with the front
	// page; those now fall through to the catch-all at the bottom.
	mux.Handle("GET /{$}", optionalAuth(http.HandlerFunc(h.home)))
	mux.Handle("GET /login", optionalAuth(http.HandlerFunc(h.loginPage)))
	mux.HandleFunc("POST /login", h.loginSubmit)
	mux.Handle("GET /register", optionalAuth(http.HandlerFunc(h.registerPage)))
	mux.HandleFunc("POST /register", h.registerSubmit)
	mux.HandleFunc("POST /logout", h.logoutSubmit)

	// Everything that reads/writes a user's own library requires a valid
	// session.
	// Cover images are relayed through our own origin (covers.go). Behind
	// the session like everything else: covers only appear on a logged-in
	// visitor's pages, so there is no reason to relay for anyone else.
	mux.Handle("GET /covers", requireAuth(http.HandlerFunc(h.cover)))
	mux.Handle("GET /scan", requireAuth(http.HandlerFunc(h.scanPage)))
	mux.Handle("GET /library", requireAuth(http.HandlerFunc(h.libraryPage)))
	// GET /books is an alias of /library's handler.
	mux.Handle("GET /books", requireAuth(http.HandlerFunc(h.libraryPage)))
	mux.Handle("GET /books/search", requireAuth(http.HandlerFunc(h.librarySearch)))
	mux.Handle("GET /books/{id}", requireAuth(http.HandlerFunc(h.bookDetail)))
	mux.Handle("POST /books/scan", requireAuth(http.HandlerFunc(h.scanSubmit)))
	mux.Handle("POST /books/manual", requireAuth(http.HandlerFunc(h.manualSubmit)))
	mux.Handle("POST /books/confirm", requireAuth(http.HandlerFunc(h.confirmSubmit)))
	mux.Handle("PATCH /books/{id}", requireAuth(http.HandlerFunc(h.bookUpdate)))
	mux.Handle("DELETE /books/{id}", requireAuth(http.HandlerFunc(h.bookDelete)))
	mux.Handle("GET /shelves", requireAuth(http.HandlerFunc(h.shelvesPage)))
	mux.Handle("POST /shelves", requireAuth(http.HandlerFunc(h.shelfCreate)))
	mux.Handle("PATCH /shelves/{id}", requireAuth(http.HandlerFunc(h.shelfRename)))
	mux.Handle("DELETE /shelves/{id}", requireAuth(http.HandlerFunc(h.shelfDelete)))
	mux.Handle("POST /shelves/{id}/books", requireAuth(http.HandlerFunc(h.shelfPlace)))
	mux.Handle("DELETE /shelves/{id}/books/{entryId}", requireAuth(http.HandlerFunc(h.shelfRemove)))
	mux.Handle("POST /shelves/{id}/books/{entryId}/move", requireAuth(http.HandlerFunc(h.shelfMove)))

	mux.Handle("GET /library/export.csv", requireAuth(http.HandlerFunc(h.libraryExport)))
	mux.Handle("POST /library/import", requireAuth(http.HandlerFunc(h.libraryImport)))

	// /admin writes to the books table every user shares, so it needs a
	// valid session AND an address on the ADMIN_EMAILS allowlist. To
	// everyone else these routes answer 404, as if they weren't here.
	mux.Handle("GET /admin", requireAuth(h.requireAdmin(h.adminPage)))
	mux.Handle("GET /admin/backfill", requireAuth(h.requireAdmin(h.adminBackfillStatus)))
	mux.Handle("POST /admin/backfill", requireAuth(h.requireAdmin(h.adminBackfill)))
	mux.Handle("POST /admin/backfill/stop", requireAuth(h.requireAdmin(h.adminBackfillStop)))

	// Anything no pattern above claims, whatever the method. Written last
	// for readability only — ServeMux picks the most specific pattern, not
	// the first registered one.
	mux.Handle("/", optionalAuth(http.HandlerFunc(h.notFound)))

	return &http.Server{
		Addr:              addr,
		Handler:           securityHeaders(gzipResponses(csrfProtection(mux))),
		ReadHeaderTimeout: 5 * time.Second,
	}
}
