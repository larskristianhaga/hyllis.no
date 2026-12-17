package lookup

import (
	"context"
	"fmt"
	"image"
	"io"
	"net/http"
	"sync"
	"time"

	// Decoders for the formats providers actually serve covers in. An
	// image in anything else (WebP, AVIF) simply fails to decode and the
	// book goes without colours, which is a gap, not an error.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/palette"
	"github.com/larskristianhaga/hyllis.no/internal/safefetch"
)

// Colorist turns the URL of a cover picture into the colours it is mostly
// made of. It is the one part of a lookup that fetches something other than
// metadata, and it lives behind an interface so the Service can be built
// without it and tested without a network.
type Colorist interface {
	Colors(ctx context.Context, url string) ([]string, error)
}

const (
	// defaultColorBudget bounds the whole colour step — both pictures
	// together, however slow the image host is. A lookup that reaches
	// this point has already made the user wait on nine providers, and
	// the colours are worth far less than the metadata, so they get a
	// short budget and are dropped without ceremony when it runs out.
	defaultColorBudget = 3 * time.Second

	// maxImageBytes caps a single picture. Covers are tens of kilobytes;
	// anything far larger is a mistake or a trap, and decoding it would
	// cost more memory than the whole rest of a lookup.
	maxImageBytes = 4 << 20
)

// HTTPColorist reads cover pictures over HTTP and runs them through
// internal/palette.
//
// The URL it is handed came out of a provider's JSON, so it is fetched
// through internal/safefetch rather than a plain client: HTTPS only, and
// only to publicly routable addresses. Without that, a provider that
// returned http://169.254.169.254/ or an address on the private network
// the API runs in would have the API fetch it — with reachability the
// server has and the reader does not.
type HTTPColorist struct {
	client   *http.Client
	maxBytes int64
}

// NewHTTPColorist builds a Colorist with sensible timeouts.
func NewHTTPColorist() *HTTPColorist {
	return &HTTPColorist{
		client:   safefetch.NewClient(defaultColorBudget),
		maxBytes: maxImageBytes,
	}
}

// Colors fetches the picture at rawURL and returns its dominant colours. A
// picture that cannot be fetched or decoded returns an error; callers treat
// that as "no colours", never as a failed lookup.
func (c *HTTPColorist) Colors(ctx context.Context, rawURL string) ([]string, error) {
	url := safefetch.NormalizeHTTPS(rawURL)
	if url == "" {
		return nil, fmt.Errorf("lookup: fetch image: %w", safefetch.ErrRefused)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("lookup: build image request: %w", err)
	}
	req.Header.Set("Accept", "image/*")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lookup: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("lookup: fetch image: status %d", resp.StatusCode)
	}

	img, _, err := image.Decode(io.LimitReader(resp.Body, c.maxBytes))
	if err != nil {
		return nil, fmt.Errorf("lookup: decode image: %w", err)
	}
	return palette.Dominant(img), nil
}

// addColors fills b's cover colours from its pictures, in place. It is
// best-effort in every direction: with no Colorist configured, no pictures,
// or a host that will not answer, b comes back as it went in. The two
// pictures are fetched at once, because waiting for them in turn would
// double what the user waits for.
//
// It deliberately never overwrites colours that are already set, so a
// cached book that came back round keeps what it had.
func (s *Service) addColors(ctx context.Context, b *book.Book) {
	if s.colors == nil || b == nil {
		return
	}
	jobs := []struct {
		what string
		url  string
		dst  *[]string
	}{
		{"cover", b.CoverURL, &b.CoverColors},
		{"back_cover", b.BackCoverURL, &b.BackCoverColors},
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.colorBudget)
	defer cancel()

	var wg sync.WaitGroup
	for _, j := range jobs {
		if j.url == "" || len(*j.dst) > 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			colors, err := s.colors.Colors(ctx, j.url)
			if err != nil {
				s.log.Info("lookup: no colours from picture", "which", j.what, "isbn", b.ISBN, "error", err)
				return
			}
			*j.dst = colors
		}()
	}
	wg.Wait()
}

// colorsPending reports whether b has a picture this Service could have
// read colours from but hasn't got them. Such a book must not be cached
// for ever: the host was probably just slow or briefly down, and a
// permanent cache entry would make that stick.
//
// With no Colorist configured it is always false. Nothing is pending if
// nothing was ever going to fetch it, and holding those entries out of the
// permanent cache would re-resolve nine providers for a gap that can never
// close.
func (s *Service) colorsPending(b *book.Book) bool {
	if s.colors == nil {
		return false
	}
	return (b.CoverURL != "" && len(b.CoverColors) == 0) ||
		(b.BackCoverURL != "" && len(b.BackCoverColors) == 0)
}
