package lookup

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/safefetch"
)

// fakeColorist answers from a table of URLs; anything else fails, as an
// image host that is down would.
type fakeColorist struct {
	mu     sync.Mutex
	byURL  map[string][]string
	calls  []string
	err    error
	block  chan struct{} // when set, Colors waits on it or the context
	called chan string
}

func (f *fakeColorist) Colors(ctx context.Context, url string) ([]string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, url)
	f.mu.Unlock()
	if f.called != nil {
		f.called <- url
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	c, ok := f.byURL[url]
	if !ok {
		return nil, errors.New("no such picture")
	}
	return c, nil
}

func (f *fakeColorist) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// bookWithPictures is a complete book that has both pictures, so the
// colour step has something to do.
func bookWithPictures(title string) book.Book {
	b := fullBook(title)
	b.CoverURL = "https://pics.test/front.jpg"
	b.BackCoverURL = "https://pics.test/back.jpg"
	return b
}

func TestResolveReadsColorsOffBothPictures(t *testing.T) {
	colors := &fakeColorist{byURL: map[string][]string{
		"https://pics.test/front.jpg": {"#8b2f2f", "#f0ece4"},
		"https://pics.test/back.jpg":  {"#f0ece4"},
	}}
	svc := fastService(fakeCache{}, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = colors

	got, err := svc.Resolve(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !slices.Equal(got.CoverColors, []string{"#8b2f2f", "#f0ece4"}) {
		t.Errorf("CoverColors = %v", got.CoverColors)
	}
	if !slices.Equal(got.BackCoverColors, []string{"#f0ece4"}) {
		t.Errorf("BackCoverColors = %v", got.BackCoverColors)
	}
}

func TestResolveWithoutAColoristFetchesNoPictures(t *testing.T) {
	// The default Service has no Colorist: a lookup is pure metadata and
	// must not reach for an image host at all.
	svc := fastService(fakeCache{}, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	got, err := svc.Resolve(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(got.CoverColors) != 0 || len(got.BackCoverColors) != 0 {
		t.Errorf("got colours %v / %v with no colorist configured", got.CoverColors, got.BackCoverColors)
	}
}

func TestAPictureThatWontLoadCostsTheBookNothingButItsColors(t *testing.T) {
	colors := &fakeColorist{err: errors.New("image host down")}
	svc := fastService(fakeCache{}, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = colors

	got, err := svc.Resolve(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Resolve: %v, want the book anyway", err)
	}
	if got.Title != "Rødstrupe" {
		t.Errorf("Title = %q, want the metadata untouched", got.Title)
	}
	if len(got.CoverColors) != 0 {
		t.Errorf("CoverColors = %v, want none", got.CoverColors)
	}
}

func TestABookWhosePicturesDidntLoadIsNotCachedForever(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = &fakeColorist{err: errors.New("image host down")}

	if _, err := svc.Resolve(context.Background(), "9788203462276"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if ttl != svc.incompleteTTL {
		t.Fatalf("cached with ttl %v, want incomplete ttl %v: the host was probably just down", ttl, svc.incompleteTTL)
	}
}

func TestABookWithItsColorsIsStillCachedForever(t *testing.T) {
	var ttl time.Duration = -1
	cache := fakeCache{set: func(_ context.Context, _ string, _ *book.Book, d time.Duration) error {
		ttl = d
		return nil
	}}
	svc := fastService(cache, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = &fakeColorist{byURL: map[string][]string{
		"https://pics.test/front.jpg": {"#8b2f2f"},
		"https://pics.test/back.jpg":  {"#f0ece4"},
	}}

	if _, err := svc.Resolve(context.Background(), "9788203462276"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if ttl != 0 {
		t.Fatalf("cached with ttl %v, want 0 (forever)", ttl)
	}
}

func TestNoPictureMeansNoFetch(t *testing.T) {
	b := fullBook("Uten bilder")
	b.CoverURL = ""
	colors := &fakeColorist{}
	svc := fastService(fakeCache{}, hitBook("nb", b, 0))
	svc.colors = colors

	if _, err := svc.Resolve(context.Background(), "9788203462276"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := colors.seen(); len(got) != 0 {
		t.Errorf("fetched %v, want nothing: the book has no pictures", got)
	}
}

func TestBothPicturesAreFetchedAtOnce(t *testing.T) {
	// Each call blocks until both have arrived, so this deadlocks (and
	// times out) if they are fetched one after the other.
	both := make(chan struct{})
	var once sync.Once
	arrived := make(chan string, 2)
	colors := &fakeColorist{byURL: map[string][]string{
		"https://pics.test/front.jpg": {"#8b2f2f"},
		"https://pics.test/back.jpg":  {"#f0ece4"},
	}, block: both, called: arrived}

	go func() {
		<-arrived
		<-arrived
		once.Do(func() { close(both) })
	}()

	svc := fastService(fakeCache{}, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = colors
	svc.colorBudget = 2 * time.Second

	done := make(chan *book.Book, 1)
	go func() {
		b, err := svc.Resolve(context.Background(), "9788203462276")
		if err != nil {
			t.Error(err)
		}
		done <- b
	}()

	select {
	case got := <-done:
		if len(got.CoverColors) == 0 || len(got.BackCoverColors) == 0 {
			t.Errorf("got %v / %v, want both filled", got.CoverColors, got.BackCoverColors)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Resolve did not finish: the two pictures are not being fetched at once")
	}
}

func TestASlowImageHostOnlyCostsTheColorBudget(t *testing.T) {
	colors := &fakeColorist{block: make(chan struct{}), byURL: map[string][]string{
		"https://pics.test/front.jpg": {"#8b2f2f"},
	}}
	svc := fastService(fakeCache{}, hitBook("ark", bookWithPictures("Rødstrupe"), 0))
	svc.colors = colors
	svc.colorBudget = 150 * time.Millisecond

	start := time.Now()
	got, err := svc.Resolve(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Resolve took %v, want it capped near the colour budget", elapsed)
	}
	if got.Title != "Rødstrupe" {
		t.Errorf("Title = %q, want the book returned regardless", got.Title)
	}
}

func TestColorsAlreadyOnTheBookAreNotFetchedAgain(t *testing.T) {
	b := bookWithPictures("Rødstrupe")
	b.CoverColors = []string{"#111111"}
	colors := &fakeColorist{byURL: map[string][]string{
		"https://pics.test/back.jpg": {"#f0ece4"},
	}}
	svc := fastService(fakeCache{}, hitBook("ark", b, 0))
	svc.colors = colors

	got, err := svc.Resolve(context.Background(), "9788203462276")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !slices.Equal(got.CoverColors, []string{"#111111"}) {
		t.Errorf("CoverColors = %v, want the ones it arrived with", got.CoverColors)
	}
	if seen := colors.seen(); slices.Contains(seen, "https://pics.test/front.jpg") {
		t.Errorf("fetched %v, want the front skipped: it already had colours", seen)
	}
}

// --- HTTPColorist -------------------------------------------------------

func solidJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 60))
	for y := range 60 {
		for x := range 40 {
			img.SetRGBA(x, y, c)
		}
	}
	var buf []byte
	w := &byteWriter{&buf}
	if err := jpeg.Encode(w, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf
}

type byteWriter struct{ b *[]byte }

func (w *byteWriter) Write(p []byte) (int, error) {
	*w.b = append(*w.b, p...)
	return len(p), nil
}

// coloristAgainst builds an HTTPColorist that reaches srv. The real client
// (internal/safefetch) refuses loopback addresses, which is exactly where
// httptest lives, so the dialler is swapped for one that always connects
// to srv — the https-only rule, the certificate check and everything else
// stay on, which is why srv must be a TLS server.
//
// testHost is the name in httptest's certificate, so requests go to a URL
// that verifies.
const testHost = "https://example.com"

func coloristAgainst(t *testing.T, srv *httptest.Server) *HTTPColorist {
	t.Helper()
	c := NewHTTPColorist()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	c.client.Transport = tr
	return c
}

// A picture URL out of a provider's JSON must not be able to point the API
// at something inside the network it runs in, nor at a scheme that isn't
// the web.
func TestHTTPColoristRefusesWhatItWillNotFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a request reached a loopback server")
	}))
	defer srv.Close()

	c := NewHTTPColorist()
	for _, raw := range []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"data:image/png;base64,AAAA",
		"/relative.png",
		// Resolves and listens, but is loopback.
		"https://" + srv.Listener.Addr().String() + "/front.jpg",
		// The classic: cloud instance metadata.
		"http://169.254.169.254/latest/meta-data/",
	} {
		if _, err := c.Colors(context.Background(), raw); !errors.Is(err, safefetch.ErrRefused) {
			t.Errorf("Colors(%q) err = %v, want safefetch.ErrRefused", raw, err)
		}
	}
}

func TestHTTPColoristReadsARealJPEG(t *testing.T) {
	body := solidJPEG(t, color.RGBA{R: 0x8b, G: 0x2f, B: 0x2f, A: 0xff})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	got, err := coloristAgainst(t, srv).Colors(context.Background(), testHost+"/front.jpg")
	if err != nil {
		t.Fatalf("Colors: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("Colors returned nothing for a solid red picture")
	}
	// JPEG is lossy, so pin the neighbourhood rather than the exact value.
	if got[0][0] != '#' || got[0][1] != '8' {
		t.Errorf("Colors = %v, want a dark red first", got)
	}
}

func TestHTTPColoristReadsAPNG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 30, 30))
	for y := range 30 {
		for x := range 30 {
			img.SetRGBA(x, y, color.RGBA{R: 0x20, G: 0x40, B: 0xa0, A: 0xff})
		}
	}
	var body []byte
	if err := png.Encode(&byteWriter{&body}, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	got, err := coloristAgainst(t, srv).Colors(context.Background(), testHost+"/front.png")
	if err != nil {
		t.Fatalf("Colors: %v", err)
	}
	if len(got) != 1 || got[0] != "#2040a0" {
		t.Errorf("Colors = %v, want [#2040a0]", got)
	}
}

func TestHTTPColoristRejectsWhatIsNotAPicture(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>not a picture at all</html>"))
	}))
	defer srv.Close()

	if _, err := coloristAgainst(t, srv).Colors(context.Background(), testHost); err == nil {
		t.Error("Colors: want an error for something that isn't an image")
	}
}

func TestHTTPColoristReportsANon200(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer srv.Close()

	if _, err := coloristAgainst(t, srv).Colors(context.Background(), testHost); err == nil {
		t.Error("Colors: want an error for a 404")
	}
}

func TestHTTPColoristStopsReadingAnEndlessBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	c := coloristAgainst(t, srv)
	c.maxBytes = 256 << 10
	// It must come back with a decode error rather than reading for ever.
	done := make(chan error, 1)
	go func() {
		_, err := c.Colors(context.Background(), testHost)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Colors: want an error for a body that is not a picture")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Colors kept reading an endless body")
	}
}
