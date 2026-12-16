// Package backfill re-runs ISBN lookups for books that are already in the
// database and fills in what their shared row is missing.
//
// It exists because a book only ever learns a new field by being looked up:
// bindings, back covers and categories arrived with the ARK provider long
// after most rows were saved, and the normal way a row catches up is the
// owner scanning it again. A shelf drawn from rows with no binding is flat
// — every book the default 210 mm — which reads as "we don't know" rather
// than as a shelf. This walks the rows instead, so the shelves have real
// heights without anyone fetching the books off them.
//
// The job is the scan path's enrichment, in bulk and with no user: it only
// ever passes lookup results to the Enricher, which applies book.Enrich's
// rules (empty fields filled, existing values never overwritten, a
// hand-typed row replaced by a provider that now knows the ISBN). It writes
// nothing of its own and takes nothing from a form, so running it twice is
// safe and the second run is mostly cache hits.
//
// The package is deliberately free of database, HTTP and Redis code: it
// takes the three small interfaces below and is driven from main.go.
package backfill

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// Books reads the shared book rows. shelf.Service satisfies it, and
// satisfies Enricher too, so one object covers both halves of a run.
type Books interface {
	AllBooks(ctx context.Context) ([]*book.Book, error)
}

// Lookups resolves an ISBN through the lookup API's cache → providers
// chain. It is satisfied by *api.Client.
type Lookups interface {
	Lookup(ctx context.Context, isbn string) (*book.Book, error)
}

// Enricher merges a lookup result into the stored row for the same ISBN and
// returns the row as it now stands. It is satisfied by *shelf.Service.
type Enricher interface {
	Enrich(ctx context.Context, found book.Book) (*book.Book, error)
}

// Options configures a run.
type Options struct {
	// DryRun looks everything up and reports what would change without
	// writing a single row.
	DryRun bool
	// Limit stops after looking up this many books. 0 means no limit.
	// Useful for trying the job on a handful of rows first.
	Limit int
	// Progress, when set, is called after each book with the counts so
	// far. It is how a caller watching a run (the admin page) shows what
	// is happening without waiting for the end. It is called from the
	// goroutine running the walk, one at a time, and is given its own
	// copy, so it may be read from elsewhere.
	Progress func(Result)
	// All looks every book up again instead of only the ones a lookup
	// could still improve. It is how a full resync is asked for: after
	// the cache's key version is bumped, every lookup goes back out to
	// the providers and fetches the pictures again, so this is what
	// refreshes a whole library rather than patching its gaps.
	All bool
	// Delay is how long to wait between lookups. A lookup that misses the
	// Redis cache fans out to nine external providers, one of which bills
	// us a quota, so the default pace is deliberately unhurried rather
	// than as fast as the database can hand over ISBNs.
	Delay time.Duration
}

// DefaultDelay is the pause between lookups when Options.Delay is zero.
const DefaultDelay = time.Second

// Result counts what a run did. Every book that was looked up falls into
// exactly one of Enriched, Unchanged, NotFound and Failed.
type Result struct {
	// Scanned is how many rows the job read.
	Scanned int
	// Candidates is how many of those are to be looked up: the ones a
	// lookup could still improve (see worthALookup), or every book that
	// has an ISBN when Options.All is set. The rest were skipped without
	// a lookup.
	Candidates int
	// LookedUp is how many lookups were actually made — Candidates, less
	// whatever Limit or a cancelled context cut off.
	LookedUp int
	// Enriched is how many rows gained at least one field (would have, in
	// a dry run).
	Enriched int
	// Unchanged is how many rows the lookup had nothing new for.
	Unchanged int
	// NotFound is how many ISBNs every provider missed.
	NotFound int
	// Failed is how many lookups or writes errored. The run continues past
	// these: one unreachable provider shouldn't cost the whole walk.
	Failed int
	// Replaced is how many hand-typed rows a provider replaced wholesale —
	// worth reporting on its own, because it is the one case where an
	// existing value changes rather than an empty one being filled.
	Replaced int
	// Fields counts, per field name, how many rows it changed on.
	Fields map[string]int
}

// Run walks every book, looks up the ones a lookup could still improve, and
// enriches them. It returns what it did even when it ends early: a
// cancelled context (Ctrl-C, or a deadline) stops the walk and comes back
// with the counts so far alongside ctx.Err(), so the caller can still
// report the run. Individual lookup and write failures are counted and
// logged, never fatal.
func Run(ctx context.Context, books Books, lookups Lookups, enricher Enricher, log *slog.Logger, opts Options) (*Result, error) {
	if opts.Delay <= 0 {
		opts.Delay = DefaultDelay
	}
	res := &Result{Fields: map[string]int{}}

	all, err := books.AllBooks(ctx)
	if err != nil {
		return res, err
	}
	res.Scanned = len(all)

	var todo []*book.Book
	for _, b := range all {
		if b.ISBN != "" && (opts.All || worthALookup(b)) {
			todo = append(todo, b)
		}
	}
	res.Candidates = len(todo)
	if opts.Limit > 0 && len(todo) > opts.Limit {
		todo = todo[:opts.Limit]
	}

	log.Info("backfill: starting",
		"books", res.Scanned, "candidates", res.Candidates, "to_look_up", len(todo),
		"all", opts.All, "dry_run", opts.DryRun, "delay", opts.Delay)

	for i, stored := range todo {
		if i > 0 {
			if err := sleep(ctx, opts.Delay); err != nil {
				return res, err
			}
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.LookedUp++
		if err := one(ctx, lookups, enricher, log, opts, stored, res); err != nil {
			report(opts, res)
			return res, err
		}
		report(opts, res)
	}

	log.Info("backfill: done",
		"looked_up", res.LookedUp, "enriched", res.Enriched, "unchanged", res.Unchanged,
		"not_found", res.NotFound, "failed", res.Failed, "replaced_manual", res.Replaced,
		"dry_run", opts.DryRun)
	return res, nil
}

// report hands the counts so far to a watching caller, as a copy: Result
// carries a map, so passing it as it stands would let the caller read it
// while the walk writes to it.
func report(opts Options, res *Result) {
	if opts.Progress == nil {
		return
	}
	snapshot := *res
	snapshot.Fields = maps.Clone(res.Fields)
	opts.Progress(snapshot)
}

// worthALookup reports whether a fresh lookup could still improve b.
//
// It is Book.Incomplete plus one case of its own. Cover colours are
// deliberately not part of Incomplete: they are derived from a picture
// rather than reported by a provider, so a scan has no business
// re-resolving nine sources for them. A one-off job does: a row with a
// picture and no colours is exactly what this is here to fix, and the
// lookup behind it is a cache hit whose cached entry now carries them.
func worthALookup(b *book.Book) bool {
	if b.Incomplete() {
		return true
	}
	return (b.CoverURL != "" && len(b.CoverColors) == 0) ||
		(b.BackCoverURL != "" && len(b.BackCoverColors) == 0)
}

// one handles a single book. It returns an error only when the whole run
// should stop (a cancelled context); everything else is counted in res.
func one(ctx context.Context, lookups Lookups, enricher Enricher, log *slog.Logger, opts Options, stored *book.Book, res *Result) error {
	found, err := lookups.Lookup(ctx, stored.ISBN)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return ctx.Err()
	case api.IsCode(err, api.CodeNotFound):
		res.NotFound++
		log.Debug("backfill: no provider knows this isbn", "isbn", stored.ISBN)
		return nil
	default:
		res.Failed++
		log.Warn("backfill: lookup failed", "isbn", stored.ISBN, "error", err)
		return nil
	}

	// book.Enrich is pure, so a dry run can show exactly what a real one
	// would write without touching the row. A real run uses what the
	// Enricher actually stored, which is authoritative: it re-reads and
	// retries the compare-and-swap, so it can differ from this preview if
	// someone scanned the same book in the meantime.
	before := *stored
	after, changed := book.Enrich(before, *found)

	if !opts.DryRun && changed {
		saved, err := enricher.Enrich(ctx, *found)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			res.Failed++
			log.Warn("backfill: enrich failed", "isbn", stored.ISBN, "error", err)
			return nil
		}
		after = *saved
		changed = len(changedFields(before, after)) > 0 || before.Source != after.Source
	}

	if !changed {
		res.Unchanged++
		return nil
	}

	res.Enriched++
	fields := changedFields(before, after)
	for _, f := range fields {
		res.Fields[f]++
	}
	if before.Source == "manual" && after.Source != "manual" {
		res.Replaced++
	}
	log.Info("backfill: enriched",
		"isbn", stored.ISBN, "title", after.Title, "from", found.Source,
		"fields", fields, "was_manual", before.Source == "manual", "dry_run", opts.DryRun)
	return nil
}

// changedFields names the fields that differ between before and after, in
// the order they appear on a book. For an ordinary row that is the same as
// "went from empty to filled", because book.Enrich never overwrites a value
// there. For a hand-typed row, which a provider replaces wholesale, it is
// not: the title and author a user typed can change too, and that is the one
// case worth seeing in the log rather than inferring from was_manual.
func changedFields(before, after book.Book) []string {
	var out []string
	str := func(name, b, a string) {
		if b != a {
			out = append(out, name)
		}
	}
	num := func(name string, b, a int) {
		if b != a {
			out = append(out, name)
		}
	}
	str("title", before.Title, after.Title)
	str("author", before.Author, after.Author)
	str("publisher", before.Publisher, after.Publisher)
	num("year", before.Year, after.Year)
	str("cover_url", before.CoverURL, after.CoverURL)
	str("language", before.Language, after.Language)
	num("pages", before.Pages, after.Pages)
	str("format", before.Format, after.Format)
	str("back_cover_url", before.BackCoverURL, after.BackCoverURL)
	list := func(name string, b, a []string) {
		if !slices.Equal(b, a) {
			out = append(out, name)
		}
	}
	list("categories", before.Categories, after.Categories)
	list("cover_colors", before.CoverColors, after.CoverColors)
	list("back_cover_colors", before.BackCoverColors, after.BackCoverColors)
	return out
}

// sleep waits for d, or returns early if ctx is cancelled first.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
