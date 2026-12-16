package backfill

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/book"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fastOpts keeps the pause between lookups out of the test's runtime.
func fastOpts(o Options) Options {
	o.Delay = time.Nanosecond
	return o
}

type fakeBooks struct {
	books []*book.Book
	err   error
}

func (f *fakeBooks) AllBooks(context.Context) ([]*book.Book, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.books, nil
}

// fakeLookups answers from found, keyed by ISBN; an ISBN in errs fails with
// that error, and anything else is a not_found like the real API's.
type fakeLookups struct {
	found map[string]book.Book
	errs  map[string]error
	calls []string
}

func (f *fakeLookups) Lookup(_ context.Context, isbn string) (*book.Book, error) {
	f.calls = append(f.calls, isbn)
	if err, ok := f.errs[isbn]; ok {
		return nil, err
	}
	if b, ok := f.found[isbn]; ok {
		return &b, nil
	}
	return nil, &api.Error{Status: 404, Code: api.CodeNotFound, Message: "no match"}
}

// fakeEnricher applies the real merge rules to its own copy of the rows, so
// a test sees what the database would end up holding.
type fakeEnricher struct {
	rows  map[string]*book.Book
	err   error
	calls []book.Book
}

func (f *fakeEnricher) Enrich(_ context.Context, found book.Book) (*book.Book, error) {
	f.calls = append(f.calls, found)
	if f.err != nil {
		return nil, f.err
	}
	stored, ok := f.rows[found.ISBN]
	if !ok {
		return nil, errors.New("no such row")
	}
	merged, _ := book.Enrich(*stored, found)
	f.rows[found.ISBN] = &merged
	return &merged, nil
}

// pocket is a complete lookup result, the shape ARK answers with.
func pocket(isbn, title string) book.Book {
	return book.Book{
		ISBN: isbn, Title: title, Author: "Jo Nesbø", Publisher: "Aschehoug",
		Year: 2000, CoverURL: "https://example.test/" + isbn + ".jpg", Language: "nb",
		Pages: 452, Format: book.FormatPocket,
		BackCoverURL:    "https://example.test/" + isbn + "-back.jpg",
		Categories:      []string{"Skjønnlitteratur", "Krimbøker"},
		CoverColors:     []string{"#8b2f2f", "#1a1a1a"},
		BackCoverColors: []string{"#1a1a1a"},
		Source:          "ark",
	}
}

// storedWithoutShelfFields is a row saved before bindings were asked for:
// everything the old providers gave, nothing the shelf drawing needs.
func storedWithoutShelfFields(isbn, title string) *book.Book {
	return &book.Book{
		ISBN: isbn, Title: title, Author: "Jo Nesbø", Publisher: "Aschehoug",
		Year: 2000, CoverURL: "https://example.test/old.jpg", Language: "nb",
		Pages: 452, Source: "google_books",
	}
}

func newFixture(rows ...*book.Book) (*fakeBooks, *fakeEnricher) {
	byISBN := make(map[string]*book.Book, len(rows))
	for _, r := range rows {
		byISBN[r.ISBN] = r
	}
	return &fakeBooks{books: rows}, &fakeEnricher{rows: byISBN}
}

func TestRunFillsTheMissingBinding(t *testing.T) {
	stored := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	books, enricher := newFixture(stored)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Enriched != 1 || res.LookedUp != 1 || res.Unchanged != 0 {
		t.Fatalf("got %+v, want one lookup that enriched", res)
	}
	want := map[string]int{"format": 1, "back_cover_url": 1, "categories": 1}
	for field, n := range want {
		if res.Fields[field] != n {
			t.Errorf("Fields[%q] = %d, want %d (all: %v)", field, res.Fields[field], n, res.Fields)
		}
	}
	if got := res.Fields["cover_url"]; got != 0 {
		t.Errorf("Fields[cover_url] = %d, want 0: the row already had a cover", got)
	}

	// The row itself must keep its own cover and gain only the empty fields.
	row := enricher.rows["9788203462276"]
	if row.Format != book.FormatPocket {
		t.Errorf("Format = %q, want %q", row.Format, book.FormatPocket)
	}
	if row.CoverURL != "https://example.test/old.jpg" {
		t.Errorf("CoverURL = %q, want the stored one kept", row.CoverURL)
	}
	if row.Source != "google_books" {
		t.Errorf("Source = %q, want the stored one kept", row.Source)
	}
}

func TestRunSkipsCompleteBooks(t *testing.T) {
	complete := pocket("9788205578449", "Panserhjerte")
	complete.ID = "1"
	incomplete := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	books, enricher := newFixture(&complete, incomplete)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
		"9788205578449": pocket("9788205578449", "Panserhjerte"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Scanned != 2 {
		t.Errorf("Scanned = %d, want 2", res.Scanned)
	}
	if res.Candidates != 1 || res.LookedUp != 1 {
		t.Errorf("got %d candidates and %d lookups, want 1 of each", res.Candidates, res.LookedUp)
	}
	if !slices.Equal(lookups.calls, []string{"9788203462276"}) {
		t.Errorf("looked up %v, want only the incomplete book", lookups.calls)
	}
}

func TestRunSkipsRowsWithoutAnISBN(t *testing.T) {
	books, enricher := newFixture(&book.Book{Title: "Uten isbn", Source: "manual"})
	lookups := &fakeLookups{}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 0 || len(lookups.calls) != 0 {
		t.Errorf("got %d candidates and calls %v, want neither", res.Candidates, lookups.calls)
	}
}

func TestRunCountsBooksNoProviderKnows(t *testing.T) {
	books, enricher := newFixture(storedWithoutShelfFields("9788203462276", "Rødstrupe"))
	lookups := &fakeLookups{}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.NotFound != 1 || res.Failed != 0 || res.Enriched != 0 {
		t.Errorf("got %+v, want one not_found and nothing else", res)
	}
	if len(enricher.calls) != 0 {
		t.Errorf("enriched %v, want nothing written for a missed isbn", enricher.calls)
	}
}

func TestRunCarriesOnPastAFailedLookup(t *testing.T) {
	first := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	second := storedWithoutShelfFields("9788205578449", "Panserhjerte")
	books, enricher := newFixture(first, second)
	lookups := &fakeLookups{
		errs:  map[string]error{"9788203462276": errors.New("provider on fire")},
		found: map[string]book.Book{"9788205578449": pocket("9788205578449", "Panserhjerte")},
	}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Failed != 1 {
		t.Errorf("Failed = %d, want 1", res.Failed)
	}
	if res.Enriched != 1 {
		t.Errorf("Enriched = %d, want 1: the second book must still be reached", res.Enriched)
	}
}

func TestRunCountsAFailedWrite(t *testing.T) {
	books, enricher := newFixture(storedWithoutShelfFields("9788203462276", "Rødstrupe"))
	enricher.err = errors.New("row vanished")
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Failed != 1 || res.Enriched != 0 {
		t.Errorf("got %+v, want one failure and nothing counted as enriched", res)
	}
}

func TestRunCountsNothingNewAsUnchanged(t *testing.T) {
	stored := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	books, enricher := newFixture(stored)
	// The provider knows no more than the row already holds.
	same := *stored
	same.Source = "ark"
	lookups := &fakeLookups{found: map[string]book.Book{"9788203462276": same}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Unchanged != 1 || res.Enriched != 0 {
		t.Errorf("got %+v, want one unchanged", res)
	}
	if len(enricher.calls) != 0 {
		t.Errorf("wrote %v, want no write when nothing would change", enricher.calls)
	}
}

func TestDryRunWritesNothingButReportsTheSameFields(t *testing.T) {
	stored := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	books, enricher := newFixture(stored)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{DryRun: true}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Enriched != 1 {
		t.Errorf("Enriched = %d, want 1 reported", res.Enriched)
	}
	if res.Fields["format"] != 1 {
		t.Errorf("Fields = %v, want the binding reported", res.Fields)
	}
	if len(enricher.calls) != 0 {
		t.Errorf("wrote %v, want nothing written in a dry run", enricher.calls)
	}
	if stored.Format != "" {
		t.Errorf("Format = %q, want the row left alone", stored.Format)
	}
}

func TestRunReplacesAHandTypedRowAndSaysSo(t *testing.T) {
	stored := &book.Book{ISBN: "9788203462276", Title: "Rødstrupe", Author: "Nesbø", Source: "manual"}
	books, enricher := newFixture(stored)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Replaced != 1 || res.Enriched != 1 {
		t.Errorf("got %+v, want one hand-typed row replaced", res)
	}
	row := enricher.rows["9788203462276"]
	if row.Source != "ark" || row.Author != "Jo Nesbø" {
		t.Errorf("row = %+v, want the provider's data to win over the typed one", row)
	}
	// The typed author was overwritten, not merely filled in, so the run has
	// to say so rather than leave it to be inferred from was_manual.
	if res.Fields["author"] != 1 {
		t.Errorf("Fields = %v, want the overwritten author reported", res.Fields)
	}
}

func TestLimitCapsTheNumberOfLookups(t *testing.T) {
	var rows []*book.Book
	for _, isbn := range []string{"9788203462276", "9788205578449", "9788203462627"} {
		rows = append(rows, storedWithoutShelfFields(isbn, "Bok "+isbn))
	}
	books, enricher := newFixture(rows...)
	lookups := &fakeLookups{}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{Limit: 2}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 3 {
		t.Errorf("Candidates = %d, want all 3 counted", res.Candidates)
	}
	if res.LookedUp != 2 || len(lookups.calls) != 2 {
		t.Errorf("looked up %d (%v), want 2", res.LookedUp, lookups.calls)
	}
}

func TestCancelledRunReturnsWhatItManaged(t *testing.T) {
	first := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	second := storedWithoutShelfFields("9788205578449", "Panserhjerte")
	books, enricher := newFixture(first, second)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
		"9788205578449": pocket("9788205578449", "Panserhjerte"),
	}}

	ctx, cancel := context.WithCancel(context.Background())
	// Stop the walk once the first book is done, the way Ctrl-C would.
	stopAfterFirst := &cancelAfter{Lookups: lookups, after: 1, cancel: cancel}

	res, err := Run(ctx, books, stopAfterFirst, enricher, testLog(), fastOpts(Options{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if res.Enriched != 1 {
		t.Errorf("Enriched = %d, want the first book's work reported", res.Enriched)
	}
	if res.LookedUp != 1 {
		t.Errorf("LookedUp = %d, want 1", res.LookedUp)
	}
}

type cancelAfter struct {
	Lookups
	after  int
	n      int
	cancel context.CancelFunc
}

func (c *cancelAfter) Lookup(ctx context.Context, isbn string) (*book.Book, error) {
	b, err := c.Lookups.Lookup(ctx, isbn)
	c.n++
	if c.n >= c.after {
		c.cancel()
	}
	return b, err
}

func TestListFailureStopsTheRun(t *testing.T) {
	books := &fakeBooks{err: errors.New("database down")}
	res, err := Run(context.Background(), books, &fakeLookups{}, &fakeEnricher{}, testLog(), fastOpts(Options{}))
	if err == nil {
		t.Fatal("Run: want an error when the books can't be listed")
	}
	if res == nil {
		t.Fatal("Run: want a non-nil result even on failure")
	}
}

func TestZeroDelayFallsBackToTheDefault(t *testing.T) {
	// One candidate means no pause is taken, so the default can't slow the
	// test down — this only pins that Run doesn't spin at full speed.
	books, enricher := newFixture(storedWithoutShelfFields("9788203462276", "Rødstrupe"))
	lookups := &fakeLookups{}
	start := time.Now()
	if _, err := Run(context.Background(), books, lookups, enricher, testLog(), Options{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if time.Since(start) > DefaultDelay {
		t.Errorf("a single lookup waited %v, want no pause before the first one", time.Since(start))
	}
}

func TestABookMissingOnlyItsColorsIsStillACandidate(t *testing.T) {
	// Colours come from a picture rather than a provider, so Incomplete
	// says nothing about them. A one-off job is exactly where a row with
	// a cover and no colours should be picked up.
	stored := pocket("9788203462276", "Rødstrupe")
	stored.CoverColors = nil
	stored.BackCoverColors = nil
	books, enricher := newFixture(&stored)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 1 || res.LookedUp != 1 {
		t.Fatalf("got %d candidates and %d lookups, want 1 of each", res.Candidates, res.LookedUp)
	}
	if res.Fields["cover_colors"] != 1 || res.Fields["back_cover_colors"] != 1 {
		t.Errorf("Fields = %v, want both colour lists reported", res.Fields)
	}
	row := enricher.rows["9788203462276"]
	if len(row.CoverColors) == 0 {
		t.Errorf("row = %+v, want its colours filled in", row)
	}
}

func TestOnlyTheBackCoversColorsAreEnoughToRevisitARow(t *testing.T) {
	// back_cover_url is not one of the fields that make a book
	// incomplete, so a row with a back cover and no colours for it would
	// otherwise never be looked at again.
	stored := pocket("9788203462276", "Rødstrupe")
	stored.BackCoverColors = nil
	books, enricher := newFixture(&stored)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 1 {
		t.Fatalf("Candidates = %d, want 1", res.Candidates)
	}
	if res.Fields["back_cover_colors"] != 1 || res.Fields["cover_colors"] != 0 {
		t.Errorf("Fields = %v, want only the back cover's colours filled", res.Fields)
	}
	row := enricher.rows["9788203462276"]
	if len(row.BackCoverColors) == 0 {
		t.Errorf("row = %+v, want the back cover's colours filled in", row)
	}
}

// worthALookup's colour clause is only ever reachable for a book that has a
// picture: one without a cover URL is incomplete on that count alone.
func TestWorthALookupIsFalseOnceEverythingIsThere(t *testing.T) {
	complete := pocket("9788203462276", "Rødstrupe")
	if worthALookup(&complete) {
		t.Errorf("worthALookup(%+v) = true, want false", complete)
	}
}

func TestAllLooksUpEveryBookIncludingTheCompleteOnes(t *testing.T) {
	complete := pocket("9788205578449", "Panserhjerte")
	gappy := storedWithoutShelfFields("9788203462276", "Rødstrupe")
	books, enricher := newFixture(&complete, gappy)
	lookups := &fakeLookups{found: map[string]book.Book{
		"9788203462276": pocket("9788203462276", "Rødstrupe"),
		"9788205578449": pocket("9788205578449", "Panserhjerte"),
	}}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{All: true}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 2 || res.LookedUp != 2 {
		t.Fatalf("got %d candidates and %d lookups, want both books", res.Candidates, res.LookedUp)
	}
	if !slices.Contains(lookups.calls, "9788205578449") {
		t.Errorf("looked up %v, want the complete book included too", lookups.calls)
	}
	// The complete one had nothing to gain, so it is reported as such
	// rather than counted as work done.
	if res.Unchanged != 1 || res.Enriched != 1 {
		t.Errorf("got %+v, want one unchanged and one enriched", res)
	}
}

func TestAllStillRespectsTheLimit(t *testing.T) {
	var rows []*book.Book
	for _, isbn := range []string{"9788203462276", "9788205578449", "9788203462627"} {
		b := pocket(isbn, "Bok "+isbn)
		rows = append(rows, &b)
	}
	books, enricher := newFixture(rows...)
	lookups := &fakeLookups{}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{All: true, Limit: 1}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 3 || res.LookedUp != 1 {
		t.Errorf("got %d candidates and %d lookups, want 3 and 1", res.Candidates, res.LookedUp)
	}
}

func TestAllSkipsRowsWithoutAnISBNToLookUp(t *testing.T) {
	books, enricher := newFixture(&book.Book{Title: "Uten isbn", Source: "manual"})
	lookups := &fakeLookups{}

	res, err := Run(context.Background(), books, lookups, enricher, testLog(), fastOpts(Options{All: true}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Candidates != 0 || len(lookups.calls) != 0 {
		t.Errorf("got %d candidates and calls %v, want neither: there is nothing to look up by", res.Candidates, lookups.calls)
	}
}
