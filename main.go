// Command hyllis is the entrypoint for both of hyllis.no's services, which
// ship as one binary and are picked by the first argument:
//
//	hyllis api   ISBN lookup API (internal/apiserver): owns Redis and the
//	             external book providers, nothing else. Listens on PORT
//	             (default 8081).
//	hyllis web   Web app (internal/webapp): HTMX pages, static assets, the
//	             Supabase login flow and the user's bookshelf in Postgres
//	             (internal/shelf). Calls the API at API_URL only to resolve
//	             a scanned ISBN. Listens on PORT (default 8080).
//	hyllis       Both in one process (local development / plain docker run):
//	             the API on 127.0.0.1:API_PORT (default 8081) and the web app
//	             on PORT (default 8080), wired to each other over loopback.
//
//	hyllis backfill
//	             One-off job, not a server: re-looks-up the books already in
//	             the database and fills in what their shared row is missing
//	             (internal/backfill). Needs the web app's DATABASE_URL and
//	             API_URL and nothing of the API's: it calls the lookup API
//	             over HTTP, exactly as the web app does. Flags: -dry-run,
//	             -limit, -delay.
//
// In production they run as separate Fly apps (fly.toml for the web app,
// fly.api.toml for the API): the web app holds the database credentials,
// the API holds the Redis and Google Books ones, and neither has the other's.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
	"github.com/uptrace/bun"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/apiserver"
	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/backfill"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/cover"
	"github.com/larskristianhaga/hyllis.no/internal/db"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/user"
	"github.com/larskristianhaga/hyllis.no/internal/web"
	"github.com/larskristianhaga/hyllis.no/internal/webapp"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// .env is for local development only (gitignored, never present in the
	// Docker image or on Fly, which inject real env vars/secrets directly).
	// A missing file is expected in those environments, so the error is
	// intentionally ignored rather than failing startup.
	if err := godotenv.Load(); err == nil {
		logger.Info("loaded .env")
	}

	mode := "all"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// backfill runs to completion and exits instead of listening, so it
	// leaves the server plumbing below alone.
	if mode == "backfill" {
		if err := runBackfill(ctx, logger, os.Args[2:]); err != nil {
			logger.Error("backfill failed", "error", err)
			os.Exit(1)
		}
		return
	}

	var (
		servers []*http.Server
		cleanup func()
		err     error
	)
	switch mode {
	case "api":
		servers, err = apiServers(ctx, logger, ":"+envOr("PORT", "8081"))
	case "web":
		// A deployed web app must never silently fall back to in-memory
		// storage: that would show every user an empty shelf.
		servers, cleanup, err = webServers(ctx, logger, ":"+envOr("PORT", "8080"), os.Getenv("API_URL"), true)
	case "all":
		apiAddr := "127.0.0.1:" + envOr("API_PORT", "8081")
		servers, err = apiServers(ctx, logger, apiAddr)
		if err == nil {
			var web []*http.Server
			web, cleanup, err = webServers(ctx, logger, ":"+envOr("PORT", "8080"), envOr("API_URL", "http://"+apiAddr), false)
			servers = append(servers, web...)
		}
	default:
		err = fmt.Errorf("unknown mode %q (want api, web, backfill or nothing)", mode)
	}
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		logger.Error("startup failed", "mode", mode, "error", err)
		os.Exit(1)
	}

	for _, srv := range servers {
		go func() {
			logger.Info("starting server", "mode", mode, "addr", srv.Addr)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("server error", "addr", srv.Addr, "error", err)
				stop()
			}
		}()
	}

	<-ctx.Done()
	logger.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	failed := false
	// Shut down in reverse start order: the web app before the API it calls.
	for i := len(servers) - 1; i >= 0; i-- {
		if err := servers[i].Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "addr", servers[i].Addr, "error", err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	logger.Info("stopped")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// apiServers builds the ISBN lookup API server and what it owns: the ISBN
// cache and the lookup providers. It is public (no authentication) and
// never touches the database.
func apiServers(ctx context.Context, logger *slog.Logger, addr string) ([]*http.Server, error) {
	redisClient, err := newRedisClient(ctx, logger)
	if err != nil {
		return nil, fmt.Errorf("connect to redis: %w", err)
	}
	cache, coverStore := newCaches(redisClient)

	providers := []lookup.Provider{
		lookup.NewGoogleBooksProvider(os.Getenv("GOOGLE_BOOKS_API_KEY")),
		lookup.NewOpenLibraryProvider(),
		lookup.NewNBProvider(),
		lookup.NewBibliotekenesProvider(),
		lookup.NewNorliProvider(),
		lookup.NewArkProvider(),
		lookup.NewPlatekompanietProvider(),
	}
	// Boktyven answers 401 without a token, so it is left out rather than
	// failing every lookup when BOKTYVEN_API_KEY isn't set (e.g. locally).
	if token := os.Getenv("BOKTYVEN_API_KEY"); token != "" {
		providers = append(providers, lookup.NewBoktyvenProvider(token))
	} else {
		logger.Warn("BOKTYVEN_API_KEY not set: Boktyven lookups disabled")
	}
	providers = append(providers, lookup.NewCappelenDammProvider())

	// The colorist reads the dominant colours out of each resolved book's
	// cover pictures. It is the only part of a lookup that fetches
	// something other than metadata, and it is best-effort: a picture
	// that won't load or decode costs the book its colours and nothing
	// else.
	lookupSvc := lookup.NewService(cache, providers, logger,
		lookup.WithColorist(lookup.NewHTTPColorist()))

	apiLog := logger.With("service", "api")
	srv := apiserver.New(addr, apiserver.Deps{
		Lookup: lookupSvc,
		Covers: cover.New(coverStore, apiLog),
		Log:    apiLog,
	})
	return []*http.Server{srv}, nil
}

// webServers builds the web app server and what it owns: Supabase Auth (to
// log users in and verify their session cookies), the database pool (with
// migrations) behind the user's bookshelf, and a client for the lookup API.
// requireDB makes a missing DATABASE_URL a startup error instead of a
// fallback to in-memory repositories.
func webServers(ctx context.Context, logger *slog.Logger, addr, apiURL string, requireDB bool) ([]*http.Server, func(), error) {
	if requireDB && os.Getenv("DATABASE_URL") == "" {
		return nil, nil, errors.New("DATABASE_URL must be set in web mode")
	}

	if apiURL == "" {
		return nil, nil, errors.New("API_URL must be set to the hyllis lookup API's base URL")
	}

	render, err := web.New()
	if err != nil {
		return nil, nil, fmt.Errorf("build template renderer: %w", err)
	}

	supabaseURL := os.Getenv("SUPABASE_URL")
	authClient := auth.NewClient(supabaseURL, os.Getenv("SUPABASE_ANON_KEY"))
	verifier, err := auth.NewVerifier(ctx, supabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("build Supabase JWKS verifier: %w", err)
	}

	pool, closeDB, err := newDB(ctx, logger)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to database: %w", err)
	}
	books, users, libraryRepo, shelfRepo := newRepositories(pool)

	log := logger.With("service", "web")
	shelfSvc := shelf.NewService(books, libraryRepo, shelfRepo, users, log)

	admins := webapp.AdminsFromEnv()
	if len(admins) == 0 {
		log.Warn("ADMIN_EMAILS not set: /admin is closed to everyone")
	}
	srv := webapp.New(addr, render, shelfSvc, api.NewClient(apiURL), verifier, authClient, admins, log)
	return []*http.Server{srv}, closeDB, nil
}

// newDB builds the shared Bun connection pool from DATABASE_URL. If it's
// unset (e.g. local development without Postgres configured), it logs a
// warning and returns a nil pool — mirroring newISBNCache's REDIS_URL
// fallback below — so newRepositories falls back to in-memory repositories
// and the app still serves, just without persistence. If DATABASE_URL is
// set but unreachable, that's a misconfiguration and startup fails fast
// (db.NewPool pings on connect). The returned close func releases the
// underlying connection pool and is a no-op for the in-memory fallback.
func newDB(ctx context.Context, logger *slog.Logger) (*bun.DB, func(), error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		logger.Warn("DATABASE_URL not set, using in-memory repositories (data will not persist)")
		return nil, func() {}, nil
	}

	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		return nil, nil, err
	}

	if err := db.RunMigrations(ctx, pool, logger); err != nil {
		return nil, nil, err
	}

	closePool := func() {
		if err := db.Close(pool); err != nil {
			logger.Error("failed to close database pool", "error", err)
		}
	}
	return pool, closePool, nil
}

// newRepositories builds the book/user/library/shelf repositories from
// pool, or their in-memory equivalents when pool is nil (see newDB).
func newRepositories(pool *bun.DB) (book.Repository, user.Repository, library.Repository, library.ShelfRepository) {
	if pool == nil {
		return book.NewMemoryRepository(book.SeedBooks()), user.NewMemoryRepository(), library.NewMemoryRepository(), library.NewMemoryShelfRepository()
	}
	return db.NewBookRepository(pool), db.NewUserRepository(pool), db.NewLibraryRepository(pool), db.NewShelfRepository(pool)
}

// newRedisClient connects to REDIS_URL, which the API uses for both of its
// caches (ISBN lookups and cover images). If it's unset (e.g. local
// development without a Redis instance), it logs a warning and returns a
// nil client so the app still serves, just uncached. If REDIS_URL is set
// but unreachable, that's a misconfiguration and startup fails fast,
// mirroring db.NewPool's ping-on-connect.
func newRedisClient(ctx context.Context, logger *slog.Logger) (redis.UniversalClient, error) {
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		logger.Warn("REDIS_URL not set, ISBN lookups and covers will not be cached")
		return nil, nil
	}

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, err
	}

	client := redis.NewClient(opts)
	if err := client.Ping(ctx).Err(); err != nil {
		return nil, err
	}
	return client, nil
}

// newCaches builds the API's two caches from a Redis client, or their
// do-nothing equivalents when there is none (see newRedisClient). They
// share one connection but not one key space: ISBN entries live under
// "isbn:v4:", cover images under "cover:v1:".
func newCaches(client redis.UniversalClient) (lookup.Cache, cover.Store) {
	if client == nil {
		return lookup.NoopCache{}, cover.NoopStore{}
	}
	return lookup.NewRedisCache(client), cover.NewRedisStore(client)
}

// runBackfill runs the one-off enrichment job over the books already in the
// database (see internal/backfill). It needs the web app's two settings —
// DATABASE_URL for the rows and API_URL for the lookups — and holds the
// same two halves the scan path does: the shelf service for the writes and
// the API client for the lookups. It deliberately does not run migrations:
// the web app owns those, and a batch job has no business changing the
// schema under it.
func runBackfill(ctx context.Context, logger *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("backfill", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "look everything up and report what would change, without writing")
	limit := fs.Int("limit", 0, "stop after this many lookups (0 = no limit)")
	all := fs.Bool("all", false, "look every book up again, not only the ones with gaps: a full resync")
	delay := fs.Duration("delay", backfill.DefaultDelay, "pause between lookups, to be kind to the providers")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL must be set in backfill mode")
	}
	apiURL := os.Getenv("API_URL")
	if apiURL == "" {
		return errors.New("API_URL must be set to the hyllis lookup API's base URL")
	}

	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	defer func() {
		if err := db.Close(pool); err != nil {
			logger.Error("failed to close database pool", "error", err)
		}
	}()

	log := logger.With("service", "backfill")
	books, users, libraryRepo, shelfRepo := newRepositories(pool)
	shelfSvc := shelf.NewService(books, libraryRepo, shelfRepo, users, log)
	client := api.NewClient(apiURL)

	// Fly stops an idle API machine; any request starts it again, and
	// paying that wait once here beats having the first lookup time out.
	if err := client.Warm(ctx); err != nil {
		log.Warn("could not reach the lookup API before starting", "url", apiURL, "error", err)
	}

	res, runErr := backfill.Run(ctx, shelfSvc, client, shelfSvc, log, backfill.Options{
		DryRun: *dryRun,
		Limit:  *limit,
		Delay:  *delay,
		All:    *all,
	})
	log.Info("backfill summary",
		"books", res.Scanned, "candidates", res.Candidates, "looked_up", res.LookedUp,
		"enriched", res.Enriched, "unchanged", res.Unchanged, "not_found", res.NotFound,
		"failed", res.Failed, "replaced_manual", res.Replaced, "fields", res.Fields,
		"all", *all, "dry_run", *dryRun)
	return runErr
}
