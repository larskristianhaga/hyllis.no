// Package lookup resolves ISBNs to book metadata following the priority
// mandated by the project: a cache first, then a set of external providers
// (Google Books, Open Library, Nasjonalbiblioteket, bibliotekenes.no, Norli, ARK, Platekompaniet, Boktyven, Cappelen Damm). The cache is always
// checked first and awaited before anything else; on a miss, all providers
// are queried concurrently (to cut latency — waiting on each one in turn is
// slow), but the *result* still respects the documented priority order: if
// several providers hit, the earliest one in the configured list wins,
// exactly as a sequential try-in-order chain would have picked. Resolve
// returns as soon as that winner is known, and gives up on slow
// higher-priority providers after a soft deadline (see Service). It has no
// dependency on any concrete storage or transport implementation beyond the
// Cache/Provider interfaces below — callers are responsible for persisting
// the resolved book.
package lookup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// ErrNotFound is returned by Cache.Get and Provider.Lookup on a miss, and by
// Service.Resolve when the cache and every provider miss (or fail) for an
// ISBN — the caller should offer manual entry at that point.
var ErrNotFound = errors.New("lookup: not found")

// ErrCachedMiss is returned by Cache.Get when the cache remembers that no
// provider knew the ISBN. It wraps ErrNotFound.
var ErrCachedMiss = fmt.Errorf("%w (cached miss)", ErrNotFound)

// Provider resolves a single ISBN against one external source of book
// metadata. Implementations should return ErrNotFound (not a wrapped HTTP
// error) for a clean miss, so Service can fall through to the next
// provider without treating it as noteworthy.
type Provider interface {
	// Name identifies the provider; it's stored on the resolved Book's
	// Source field, so it must be one of the values the books.source
	// check constraint allows ("google_books", "open_library", "nb",
	// "bibliotekenes", "norli", "ark", "platekompaniet", "boktyven", "cappelen_damm").
	Name() string
	Lookup(ctx context.Context, isbn string) (*book.Book, error)
}

// Cache is the ISBN metadata cache (Redis in production).
type Cache interface {
	// Get returns the cached book, ErrCachedMiss if the ISBN is remembered
	// as unknown to every provider, or ErrNotFound if nothing is cached.
	Get(ctx context.Context, isbn string) (*book.Book, error)
	// Set caches b. ttl 0 means no expiry.
	Set(ctx context.Context, isbn string, b *book.Book, ttl time.Duration) error
	// SetMiss remembers for ttl that no provider knows isbn.
	SetMiss(ctx context.Context, isbn string, ttl time.Duration) error
}

// Defaults for Service. They are fields on Service so tests can shrink them.
const (
	// defaultSoftDeadline is how long, from the start of a round, Resolve
	// waits for slow higher-priority providers before settling for a
	// lower-priority hit. Providers' own HTTP timeouts are 5s; nobody should
	// wait that long for a scan.
	defaultSoftDeadline = 2 * time.Second
	// defaultFillWait is how long Resolve keeps waiting, once the winner is
	// certain, for lower-priority providers that could fill the winner's
	// empty fields (cover, publisher, pages, ...).
	defaultFillWait = 500 * time.Millisecond
	// defaultHardDeadline bounds a whole provider round, whatever happens.
	defaultHardDeadline = 6 * time.Second
	// defaultMissTTL is how long "no provider knows this ISBN" is cached.
	// Short enough that a newly published book shows up within a day.
	defaultMissTTL = 24 * time.Hour
	// defaultPartialTTL is how long a hit picked before every
	// higher-priority provider answered is cached, so it gets another go.
	defaultPartialTTL = 24 * time.Hour
	// defaultIncompleteTTL is how long a certain, complete answer that still
	// lacks fields (no provider had a cover, say) is cached. Long, since
	// providers rarely change, but not for ever: a provider that adds the
	// missing cover later should get its chance to fill the gap.
	defaultIncompleteTTL = 90 * 24 * time.Hour
	// Breaker settings: skip a provider for a minute after 5 failures in a row.
	defaultBreakerThreshold = 5
	defaultBreakerCooldown  = time.Minute
)

// Service resolves ISBNs by checking the cache, then querying every
// provider concurrently and picking the highest-priority hit.
type Service struct {
	cache     Cache
	providers []Provider
	breakers  []*breaker
	log       *slog.Logger
	flight    singleflight.Group

	softDeadline  time.Duration
	fillWait      time.Duration
	hardDeadline  time.Duration
	missTTL       time.Duration
	partialTTL    time.Duration
	incompleteTTL time.Duration

	colors      Colorist
	colorBudget time.Duration
}

// Option configures a Service at construction.
type Option func(*Service)

// WithColorist makes the Service read the dominant colours out of each
// resolved book's cover pictures. Without it a lookup is pure metadata and
// fetches no images at all, which is how the tests and any caller without a
// use for colours should run.
func WithColorist(c Colorist) Option {
	return func(s *Service) { s.colors = c }
}

// NewService builds a Service. providers are in priority order, highest
// first.
func NewService(cache Cache, providers []Provider, log *slog.Logger, opts ...Option) *Service {
	breakers := make([]*breaker, len(providers))
	for i := range breakers {
		breakers[i] = newBreaker(defaultBreakerThreshold, defaultBreakerCooldown)
	}
	s := &Service{
		cache:         cache,
		providers:     providers,
		breakers:      breakers,
		log:           log,
		softDeadline:  defaultSoftDeadline,
		fillWait:      defaultFillWait,
		hardDeadline:  defaultHardDeadline,
		missTTL:       defaultMissTTL,
		partialTTL:    defaultPartialTTL,
		incompleteTTL: defaultIncompleteTTL,
		colorBudget:   defaultColorBudget,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Resolve looks up isbn in the cache first (always awaited before anything
// else). A cached miss returns ErrNotFound straight away. Otherwise every
// provider is queried concurrently; concurrent Resolve calls for the same
// ISBN share one provider round. A cache error is treated as a miss rather
// than failing the request. If nothing resolves the ISBN, Resolve returns
// ErrNotFound.
func (s *Service) Resolve(ctx context.Context, isbn string) (*book.Book, error) {
	b, err := s.cache.Get(ctx, isbn)
	switch {
	case err == nil:
		s.log.Info("lookup: resolved", "source", "cache", "isbn", isbn)
		return b, nil
	case errors.Is(err, ErrCachedMiss):
		s.log.Info("lookup: not found", "source", "cache", "isbn", isbn)
		return nil, ErrNotFound
	case !errors.Is(err, ErrNotFound):
		s.log.Warn("lookup: cache get failed, falling through to providers", "isbn", isbn, "error", err)
	}

	// The shared round must outlive any single caller that gives up, so it
	// runs detached from ctx; it is bounded by hardDeadline instead.
	ch := s.flight.DoChan(isbn, func() (any, error) {
		return s.resolveProviders(context.WithoutCancel(ctx), isbn)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		// Every caller gets its own copy of the shared result.
		cp := *res.Val.(*book.Book)
		return &cp, nil
	}
}

type providerState int

const (
	statePending providerState = iota
	stateHit
	stateMiss   // clean ErrNotFound
	stateFailed // error, timeout or skipped by its breaker
)

type providerResult struct {
	i    int
	book *book.Book
	err  error
}

// resolveProviders runs one provider round for isbn. It returns as soon as
// the winner is certain: a provider has a hit and every higher-priority
// provider has already answered. If that takes longer than softDeadline,
// it settles for the best hit it has (or the first one to arrive after the
// deadline). Providers still running when it returns are cancelled.
func (s *Service) resolveProviders(parent context.Context, isbn string) (*book.Book, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, s.hardDeadline)
	defer cancel()

	states := make([]providerState, len(s.providers))
	books := make([]*book.Book, len(s.providers))
	results := make(chan providerResult, len(s.providers))
	pending := 0

	for i, p := range s.providers {
		if !s.breakers[i].allow() {
			s.log.Info("lookup: provider skipped, circuit open", "provider", p.Name(), "isbn", isbn)
			states[i] = stateFailed
			continue
		}
		pending++
		go s.query(ctx, i, p, isbn, results)
	}

	soft := time.NewTimer(s.softDeadline)
	defer soft.Stop()
	softC := soft.C
	pastSoft := false

	var fillTimer *time.Timer
	var fillC <-chan time.Time
	fillDone := false
	defer func() {
		if fillTimer != nil {
			fillTimer.Stop()
		}
	}()

	for {
		if w, ok := certainWinner(states); ok {
			if w < 0 {
				break // everyone answered, nobody hit
			}
			// The winner is settled; lower-priority answers can only fill
			// its empty fields. Wait a little for them, not for ever.
			merged := mergeHits(states, books)
			missing := missingFields(merged)
			if pending == 0 || missing == 0 || fillDone {
				// Cut short = providers we stop waiting for might have filled a gap.
				cutShort := pending > 0 && missing > 0
				return s.finish(ctx, isbn, merged, !cutShort, start)
			}
			if fillTimer == nil {
				fillTimer = time.NewTimer(s.fillWait)
				fillC = fillTimer.C
			}
		} else if pastSoft && bestHit(states) >= 0 {
			return s.finish(ctx, isbn, mergeHits(states, books), false, start)
		}
		if pending == 0 {
			break
		}

		select {
		case r := <-results:
			pending--
			if r.err == nil {
				states[r.i], books[r.i] = stateHit, r.book
			} else if errors.Is(r.err, ErrNotFound) {
				states[r.i] = stateMiss
			} else {
				states[r.i] = stateFailed
			}
		case <-softC:
			softC, pastSoft = nil, true
		case <-fillC:
			fillC, fillDone = nil, true
		}
	}

	// Only remember a miss when every provider cleanly said so; a failure
	// or skipped provider might have known the book.
	clean := true
	for _, st := range states {
		if st != stateMiss {
			clean = false
			break
		}
	}
	if clean && len(states) > 0 {
		if err := s.cache.SetMiss(ctx, isbn, s.missTTL); err != nil {
			s.log.Warn("lookup: cache set miss failed", "isbn", isbn, "error", err)
		}
	}
	s.log.Info("lookup: no provider resolved isbn", "isbn", isbn, "cached_miss", clean, "elapsed_ms", time.Since(start).Milliseconds())
	return nil, ErrNotFound
}

// query runs one provider and reports to results and to its breaker.
func (s *Service) query(ctx context.Context, i int, p Provider, isbn string, results chan<- providerResult) {
	s.log.Info("lookup: trying provider", "provider", p.Name(), "isbn", isbn)
	b, err := p.Lookup(ctx, isbn)

	var o outcome
	switch {
	case err == nil:
		o = outcomeOK
		b.Source = p.Name()
		s.log.Info("lookup: provider response", "provider", p.Name(), "isbn", isbn, "result", "hit", "title", b.Title)
	case errors.Is(err, ErrNotFound):
		o = outcomeOK
		s.log.Info("lookup: provider response", "provider", p.Name(), "isbn", isbn, "result", "not_found")
	case errors.Is(ctx.Err(), context.Canceled):
		// We stopped waiting for it; that says nothing about the provider.
		o = outcomeIgnored
		s.log.Info("lookup: provider response", "provider", p.Name(), "isbn", isbn, "result", "cancelled")
	default:
		o = outcomeFailure
		s.log.Warn("lookup: provider response", "provider", p.Name(), "isbn", isbn, "result", "error", "error", err)
	}
	if s.breakers[i].record(o) {
		s.log.Warn("lookup: circuit opened, skipping provider for a while", "provider", p.Name())
	}
	results <- providerResult{i: i, book: b, err: err}
}

// certainWinner reports whether the round's result is settled: the index of
// the first hit when every provider before it has answered, or -1 when every
// provider answered and none hit.
func certainWinner(states []providerState) (int, bool) {
	for i, st := range states {
		switch st {
		case statePending:
			return 0, false
		case stateHit:
			return i, true
		}
	}
	return -1, true
}

// bestHit returns the index of the highest-priority hit so far, or -1.
func bestHit(states []providerState) int {
	for i, st := range states {
		if st == stateHit {
			return i
		}
	}
	return -1
}

// mergeHits builds the answer from every hit so far, in priority order: the
// highest-priority hit decides each field it has (and Source), and each
// field it lacks is taken from the first lower-priority hit that has it.
// Sources records which provider every non-empty field came from. It
// returns nil when there is no hit.
func mergeHits(states []providerState, books []*book.Book) *book.Book {
	var out *book.Book
	for i, st := range states {
		if st != stateHit {
			continue
		}
		src := books[i]
		if out == nil {
			cp := *src
			cp.Sources = map[string]string{}
			out = &cp
			for _, f := range bookFields {
				if !f.empty(out) {
					out.Sources[f.name] = src.Source
				}
			}
			continue
		}
		for _, f := range bookFields {
			if f.empty(out) && !f.empty(src) {
				f.copy(out, src)
				out.Sources[f.name] = src.Source
			}
		}
	}
	return out
}

// missingFields counts the core fields of b that are still empty — the
// ones that decide whether the answer may be cached for good. See
// bookField.core.
func missingFields(b *book.Book) int {
	n := 0
	for _, f := range bookFields {
		if f.core && f.empty(b) {
			n++
		}
	}
	return n
}

// bookField is one mergeable metadata field. name is its JSON name, used as
// the key in Book.Sources.
//
// core marks the fields that decide whether an answer counts as complete
// (see missingFields), i.e. whether it may be cached for good. The fields
// only the Norwegian booksellers report — binding, back cover, categories
// — are not core: requiring them would keep almost every book, and every
// foreign book for ever, out of the permanent cache, to re-resolve nine
// providers for something eight of them have never heard of. They are
// still merged, so a lower-priority source that has them fills them in.
type bookField struct {
	name  string
	core  bool
	empty func(*book.Book) bool
	copy  func(dst, src *book.Book)
}

var bookFields = []bookField{
	{"title", true, func(b *book.Book) bool { return b.Title == "" }, func(d, s *book.Book) { d.Title = s.Title }},
	{"author", true, func(b *book.Book) bool { return b.Author == "" }, func(d, s *book.Book) { d.Author = s.Author }},
	{"publisher", true, func(b *book.Book) bool { return b.Publisher == "" }, func(d, s *book.Book) { d.Publisher = s.Publisher }},
	{"year", true, func(b *book.Book) bool { return b.Year == 0 }, func(d, s *book.Book) { d.Year = s.Year }},
	{"cover_url", true, func(b *book.Book) bool { return b.CoverURL == "" }, func(d, s *book.Book) { d.CoverURL = s.CoverURL }},
	{"language", true, func(b *book.Book) bool { return b.Language == "" }, func(d, s *book.Book) { d.Language = s.Language }},
	{"pages", true, func(b *book.Book) bool { return b.Pages == 0 }, func(d, s *book.Book) { d.Pages = s.Pages }},
	{"format", false, func(b *book.Book) bool { return b.Format == "" }, func(d, s *book.Book) { d.Format = s.Format }},
	{"back_cover_url", false, func(b *book.Book) bool { return b.BackCoverURL == "" }, func(d, s *book.Book) { d.BackCoverURL = s.BackCoverURL }},
	{"categories", false, func(b *book.Book) bool { return len(b.Categories) == 0 }, func(d, s *book.Book) { d.Categories = slices.Clone(s.Categories) }},
}

// finish caches and returns the merged answer. A complete answer (certain
// winner, nobody cut off who could have filled a gap) with every field set
// is cached for good; one that still lacks fields for incompleteTTL, so a
// provider that adds them later gets a chance; anything else for
// partialTTL, so it gets another go soon.
func (s *Service) finish(ctx context.Context, isbn string, b *book.Book, complete bool, start time.Time) (*book.Book, error) {
	s.addColors(ctx, b)

	ttl := time.Duration(0)
	switch {
	case !complete:
		ttl = s.partialTTL
	case missingFields(b) > 0 || s.colorsPending(b):
		ttl = s.incompleteTTL
	}
	s.log.Info("lookup: resolved", "source", b.Source, "isbn", isbn, "title", b.Title,
		"complete", complete, "missing_fields", missingFields(b), "sources", b.Sources,
		"cover_colors", len(b.CoverColors), "back_cover_colors", len(b.BackCoverColors),
		"elapsed_ms", time.Since(start).Milliseconds())
	if err := s.cache.Set(ctx, isbn, b, ttl); err != nil {
		s.log.Warn("lookup: cache set failed", "isbn", isbn, "error", err)
	}
	return b, nil
}
