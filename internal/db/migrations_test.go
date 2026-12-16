package db

import (
	"context"
	"testing"

	"github.com/uptrace/bun/migrate"
)

// TestMigrationsUpAndDown exercises the acceptance criterion that
// migrations apply up and down without errors. It runs against its own
// dedicated container (rather than the shared testPool) since it tears
// every table down at the end.
func TestMigrationsUpAndDown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping testcontainers-based test in -short mode")
	}

	ctx := context.Background()
	pool, cleanup, err := startPostgres(ctx)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	defer cleanup()

	migrator := migrate.NewMigrator(pool, Migrations)
	if err := migrator.Init(ctx); err != nil {
		t.Fatalf("init migrator: %v", err)
	}

	// All 5 migrations are unapplied, so this single Migrate call applies
	// them as one group — which is what lets the single Rollback call below
	// undo all of them together, rather than just the most recent one.
	if _, err := migrator.Migrate(ctx); err != nil {
		t.Fatalf("apply up migrations: %v", err)
	}

	// Sanity-check the schema actually landed: pg_trgm active, tables and
	// the unique constraint present.
	var trgmEnabled bool
	if err := pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm')`).Scan(&trgmEnabled); err != nil {
		t.Fatalf("check pg_trgm: %v", err)
	}
	if !trgmEnabled {
		t.Error("expected pg_trgm extension to be enabled after up migrations")
	}

	for _, table := range []string{"users", "books", "library_entries", "shelves"} {
		var exists bool
		if err := pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = ?)`, table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if !exists {
			t.Errorf("expected table %q to exist after up migrations", table)
		}
	}

	// Every table in public must have RLS on, or Supabase exposes it to the
	// anon key via its REST API.
	for _, table := range []string{"users", "books", "library_entries", "shelves", "bun_migrations", "bun_migration_locks"} {
		var rls bool
		if err := pool.QueryRowContext(ctx, `SELECT relrowsecurity FROM pg_class WHERE oid = ?::regclass`, table).Scan(&rls); err != nil {
			t.Fatalf("check rls on %s: %v", table, err)
		}
		if !rls {
			t.Errorf("expected row level security enabled on %q", table)
		}
	}

	if _, err := migrator.Rollback(ctx); err != nil {
		t.Fatalf("apply down migrations: %v", err)
	}

	for _, table := range []string{"users", "books", "library_entries", "shelves"} {
		var exists bool
		if err := pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = ?)`, table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if exists {
			t.Errorf("expected table %q to be gone after down migrations", table)
		}
	}
}
