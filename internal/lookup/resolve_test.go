package lookup

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

// fastService returns a Service with short deadlines so tests run quickly.
func fastService(cache Cache, providers ...Provider) *Service {
	s := NewService(cache, providers, testLogger())
	s.softDeadline = 100 * time.Millisecond
	s.fillWait = 50 * time.Millisecond
	s.hardDeadline = 2 * time.Second
	return s
}

func hit(name, title string, delay time.Duration) fakeProvider {
	return fakeProvider{name: name, lookup: func(ctx context.Context, isbn string) (*book.Book, error) {
		select {
		case <-time.After(delay):
			return &book.Book{ISBN: isbn, Title: title}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
}

func miss(name string) fakeProvider {
	return fakeProvider{name: name, lookup: func(context.Context, string) (*book.Book, error) {
		return nil, ErrNotFound
	}}
}

func failing(name string, calls *atomic.Int32) fakeProvider {
	return fakeProvider{name: name, lookup: func(context.Context, string) (*book.Book, error) {
		if calls != nil {
			calls.Add(1)
		}
		return nil, errors.New("boom")
	}}
}

// hang blocks until the round cancels it.
func hang(name string) fakeProvider {
	return fakeProvider{name: name, lookup: func(ctx context.Context, _ string) (*book.Book, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
}

func TestResolve_ReturnsAsSoonAsTopPriorityHits(t *testing.T) {
	svc := fastService(fakeCache{}, hit("google_books", "Fra Google", 0), hang("slow"))
	svc.softDeadline = time.Hour // prove we don't need the deadline

	start := time.Now()
	b, err := svc.Resolve(context.Background(), "123")
	if err != nil || b.Source != "google_books" {
		t.Fatalf("Resolve = %+v, %v; want Google hit", b, err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("Resolve waited %v for a lower-priority provider", time.Since(start))
	}
}

func TestResolve_WaitsForHigherPriorityWithinDeadline(t *testing.T) {
	svc := fastService(fakeCache{}, hit("google_books", "Fra Google", 40*time.Millisecond), hit("nb", "Fra NB", 0))
	b, err := svc.Resolve(context.Background(), "123")
	if err != nil || b.Source != "google_books" {
		t.Fatalf("Resolve = %+v, %v; want Google to win over the faster NB", b, err)
	}
}

func TestResolve_SoftDeadlineSettlesForLowerPriority(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, hang("google_books"), hit("nb", "Fra NB", 0))

	start := time.Now()
	b, err := svc.Resolve(context.Background(), "123")
	if err != nil || b.Source != "nb" {
		t.Fatalf("Resolve = %+v, %v; want NB after deadline", b, err)
	}
	if el := time.Since(start); el < svc.softDeadline || el > time.Second {
		t.Fatalf("Resolve took %v, want about the soft deadline (%v)", el, svc.softDeadline)
	}
	if ttl != svc.partialTTL {
		t.Fatalf("cached with ttl %v, want partial ttl %v", ttl, svc.partialTTL)
	}
}

func TestResolve_CertainHitIsCachedForever(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, miss("google_books"), hitBook("nb", fullBook("Fra NB"), 0))
	if _, err := svc.Resolve(context.Background(), "123"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if ttl != 0 {
		t.Fatalf("cached with ttl %v, want 0 (forever)", ttl)
	}
}

func TestResolve_CertainHitMissingFieldsExpires(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	// Every provider answered, but nobody had a cover: cache it long, not
	// for ever, so a provider that adds the cover later can fill the gap.
	b := fullBook("Uten omslag")
	b.CoverURL = ""
	svc := fastService(cache, miss("google_books"), hitBook("nb", b, 0))
	if _, err := svc.Resolve(context.Background(), "123"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if ttl != svc.incompleteTTL || ttl == 0 {
		t.Fatalf("cached with ttl %v, want incomplete ttl %v", ttl, svc.incompleteTTL)
	}
}

func TestResolve_CleanMissIsRemembered(t *testing.T) {
	var missTTL time.Duration
	cache := fakeCache{setMiss: func(_ context.Context, _ string, d time.Duration) error {
		missTTL = d
		return nil
	}}
	svc := fastService(cache, miss("a"), miss("b"))
	if _, err := svc.Resolve(context.Background(), "123"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resolve = %v, want ErrNotFound", err)
	}
	if missTTL != svc.missTTL {
		t.Fatalf("SetMiss ttl = %v, want %v", missTTL, svc.missTTL)
	}
}

func TestResolve_MissWithFailureIsNotRemembered(t *testing.T) {
	called := false
	cache := fakeCache{setMiss: func(context.Context, string, time.Duration) error {
		called = true
		return nil
	}}
	svc := fastService(cache, miss("a"), failing("b", nil))
	if _, err := svc.Resolve(context.Background(), "123"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resolve = %v, want ErrNotFound", err)
	}
	if called {
		t.Fatal("SetMiss called although a provider failed")
	}
}

func TestResolve_CachedMissSkipsProviders(t *testing.T) {
	var calls atomic.Int32
	cache := fakeCache{get: func(context.Context, string) (*book.Book, error) { return nil, ErrCachedMiss }}
	svc := fastService(cache, failing("a", &calls))
	if _, err := svc.Resolve(context.Background(), "123"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resolve = %v, want ErrNotFound", err)
	}
	if calls.Load() != 0 {
		t.Fatal("provider called despite a cached miss")
	}
}

func TestResolve_ConcurrentCallsShareOneRound(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	p := fakeProvider{name: "google_books", lookup: func(_ context.Context, isbn string) (*book.Book, error) {
		calls.Add(1)
		<-release
		return &book.Book{ISBN: isbn, Title: "Delt"}, nil
	}}
	svc := fastService(fakeCache{}, p)

	const n = 10
	var wg sync.WaitGroup
	got := make([]*book.Book, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], _ = svc.Resolve(context.Background(), "123")
		}(i)
	}
	time.Sleep(50 * time.Millisecond) // let every caller join the flight
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("provider called %d times, want 1", calls.Load())
	}
	for i, b := range got {
		if b == nil || b.Title != "Delt" {
			t.Fatalf("caller %d got %+v", i, b)
		}
		if i > 0 && b == got[0] {
			t.Fatal("callers share the same *Book; each should get a copy")
		}
	}
}

func TestResolve_CallerCancelDoesNotAbortSharedRound(t *testing.T) {
	release := make(chan struct{})
	p := fakeProvider{name: "google_books", lookup: func(ctx context.Context, isbn string) (*book.Book, error) {
		select {
		case <-release:
			return &book.Book{ISBN: isbn, Title: "Ferdig"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	svc := fastService(fakeCache{}, p)

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := svc.Resolve(ctx, "123"); first <- err }()
	time.Sleep(20 * time.Millisecond)

	second := make(chan *book.Book, 1)
	go func() { b, _ := svc.Resolve(context.Background(), "123"); second <- b }()
	time.Sleep(20 * time.Millisecond)

	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller got %v, want context.Canceled", err)
	}
	close(release)
	if b := <-second; b == nil || b.Title != "Ferdig" {
		t.Fatalf("second caller got %+v, want the book", b)
	}
}

func TestResolve_BreakerSkipsFailingProvider(t *testing.T) {
	var calls atomic.Int32
	svc := fastService(fakeCache{}, failing("flaky", &calls), miss("nb"))

	for i := 0; i < defaultBreakerThreshold+3; i++ {
		_, _ = svc.Resolve(context.Background(), "123")
	}
	if got := calls.Load(); got != defaultBreakerThreshold {
		t.Fatalf("failing provider called %d times, want %d before the breaker opened", got, defaultBreakerThreshold)
	}
}

func TestResolve_CancelledStragglerDoesNotTripBreaker(t *testing.T) {
	svc := fastService(fakeCache{}, hit("google_books", "Fra Google", 0), hang("slow"))
	svc.softDeadline = time.Hour
	for i := 0; i < defaultBreakerThreshold+2; i++ {
		if _, err := svc.Resolve(context.Background(), "123"); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
	}
	// Give the cancelled goroutines a moment to report to the breaker.
	time.Sleep(50 * time.Millisecond)
	if !svc.breakers[1].allow() {
		t.Fatal("breaker opened for a provider we cancelled ourselves")
	}
}

func TestBreaker_OpensThenProbes(t *testing.T) {
	now := time.Unix(0, 0)
	b := newBreaker(2, time.Minute)
	b.now = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		if !b.allow() {
			t.Fatalf("call %d refused before threshold", i)
		}
		b.record(outcomeFailure)
	}
	if b.allow() {
		t.Fatal("allowed while open")
	}

	now = now.Add(time.Minute)
	if !b.allow() {
		t.Fatal("probe refused after cooldown")
	}
	if b.allow() {
		t.Fatal("second concurrent probe allowed")
	}
	b.record(outcomeFailure) // probe fails: reopen
	if b.allow() {
		t.Fatal("allowed right after failed probe")
	}

	now = now.Add(time.Minute)
	if !b.allow() {
		t.Fatal("probe refused after second cooldown")
	}
	b.record(outcomeOK) // probe ok: closed
	if !b.allow() || !b.allow() {
		t.Fatal("breaker not closed after successful probe")
	}
}

func TestBreaker_IgnoredProbeFreesSlot(t *testing.T) {
	now := time.Unix(0, 0)
	b := newBreaker(1, time.Minute)
	b.now = func() time.Time { return now }
	b.allow()
	b.record(outcomeFailure)
	now = now.Add(time.Minute)
	if !b.allow() {
		t.Fatal("probe refused")
	}
	b.record(outcomeIgnored)
	if !b.allow() {
		t.Fatal("probe slot not freed after an ignored outcome")
	}
}

func hitBook(name string, b book.Book, delay time.Duration) fakeProvider {
	return fakeProvider{name: name, lookup: func(ctx context.Context, isbn string) (*book.Book, error) {
		select {
		case <-time.After(delay):
			cp := b
			cp.ISBN = isbn
			return &cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
}

func fullBook(title string) book.Book {
	return book.Book{Title: title, Author: "A", Publisher: "P", Year: 2020, CoverURL: "https://c", Language: "nob", Pages: 100}
}

func TestResolve_MergesFieldsFromLowerPriority(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache,
		hitBook("nb", book.Book{Title: "Dragsug", Author: "Larssen, Vetle Lid", Year: 2026}, 0),
		miss("open_library"),
		hitBook("norli", book.Book{Title: "Dragsug (pocket)", Author: "Vetle Lid Larssen", Publisher: "Cappelen Damm", CoverURL: "https://norli/c.jpg", Pages: 300}, 20*time.Millisecond),
		hitBook("ark", book.Book{Title: "Dragsug", Language: "Bokmål", Pages: 999}, 30*time.Millisecond),
	)

	b, err := svc.Resolve(context.Background(), "123")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := book.Book{ISBN: "123", Title: "Dragsug", Author: "Larssen, Vetle Lid", Year: 2026,
		Publisher: "Cappelen Damm", CoverURL: "https://norli/c.jpg", Pages: 300, Language: "Bokmål", Source: "nb"}
	if b.Title != want.Title || b.Author != want.Author || b.Year != want.Year || b.Publisher != want.Publisher ||
		b.CoverURL != want.CoverURL || b.Pages != want.Pages || b.Language != want.Language || b.Source != want.Source {
		t.Fatalf("merged = %+v\nwant     %+v", *b, want)
	}
	wantSources := map[string]string{"title": "nb", "author": "nb", "year": "nb",
		"publisher": "norli", "cover_url": "norli", "pages": "norli", "language": "ark"}
	if len(b.Sources) != len(wantSources) {
		t.Fatalf("sources = %v, want %v", b.Sources, wantSources)
	}
	for k, v := range wantSources {
		if b.Sources[k] != v {
			t.Fatalf("sources[%s] = %q, want %q (all: %v)", k, b.Sources[k], v, b.Sources)
		}
	}
	if ttl != 0 {
		t.Fatalf("cached with ttl %v, want 0: every provider answered", ttl)
	}
}

func TestResolve_CompleteWinnerDoesNotWaitToFill(t *testing.T) {
	svc := fastService(fakeCache{}, hitBook("google_books", fullBook("Full"), 0), hang("slow"))
	svc.softDeadline, svc.fillWait = time.Hour, time.Hour

	start := time.Now()
	b, err := svc.Resolve(context.Background(), "123")
	if err != nil || b.Title != "Full" {
		t.Fatalf("Resolve = %+v, %v", b, err)
	}
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Fatalf("Resolve waited %v although the winner had every field", el)
	}
}

func TestResolve_FillWaitIsBoundedAndCachesPartially(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, hit("google_books", "Uten omslag", 0), hang("slow"))
	svc.softDeadline = time.Hour

	start := time.Now()
	b, err := svc.Resolve(context.Background(), "123")
	if err != nil || b.Source != "google_books" {
		t.Fatalf("Resolve = %+v, %v", b, err)
	}
	if el := time.Since(start); el < svc.fillWait || el > time.Second {
		t.Fatalf("Resolve took %v, want about fillWait (%v)", el, svc.fillWait)
	}
	if ttl != svc.partialTTL {
		t.Fatalf("cached with ttl %v, want partial %v: a provider that might fill gaps was cut off", ttl, svc.partialTTL)
	}
}

func TestResolve_WinnerWithGapsAndFailedOthersIsNotPartial(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, hit("google_books", "Uten omslag", 0), failing("down", nil), miss("nb"))
	if _, err := svc.Resolve(context.Background(), "123"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// Nobody was cut off, so it isn't partial — but it lacks fields, so it
	// gets the long incomplete TTL rather than staying for ever.
	if ttl != svc.incompleteTTL {
		t.Fatalf("cached with ttl %v, want incomplete %v: nobody was cut off, but fields are missing", ttl, svc.incompleteTTL)
	}
}
