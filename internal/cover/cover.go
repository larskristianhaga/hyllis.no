// Package cover fetches book cover images from the providers' own servers
// so that browsers never have to. It belongs to the lookup API
// (internal/apiserver), which is the only service allowed to make external
// calls, and like the ISBN cache it is backed by Redis.
//
// Why it exists: covers used to be hotlinked straight from Google Books,
// ARK, Norli and the rest, which told nine bookshops the IP address, the
// time and the exact book of every reader looking at their own shelf, and
// broke whenever one of them moved an image. The web app now points every
// <img> at its own origin and relays through here.
//
// Fetching URLs that come from elsewhere is server-side request forgery
// waiting to happen, so Proxy only ever connects to public IP addresses
// (checked after DNS resolution, on redirects too), only over HTTPS, and
// only accepts a short list of raster image types back — never SVG, which
// can carry script and would run on our own origin.
package cover

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/larskristianhaga/hyllis.no/internal/api"
)

// Errors Fetch returns. Everything else is an internal failure.
var (
	// ErrInvalidURL means the URL was unusable or pointed somewhere we
	// refuse to connect to.
	ErrInvalidURL = errors.New("cover: unusable image url")
	// ErrNotFound means the provider has no image there (any 4xx), or
	// answered with something that isn't an image we serve.
	ErrNotFound = errors.New("cover: no image at that url")
)

const (
	// maxBytes caps one image. Covers run from a few kB to a few hundred;
	// anything past this is not a cover, and the body is dropped as soon
	// as it goes over rather than being read to the end.
	maxBytes = 1 << 20
	// maxCachedBytes is the largest image kept in Redis. Bigger ones are
	// still served, just fetched again next time — a shared cache is not
	// the place for them.
	maxCachedBytes = 256 << 10
	// hitTTL is how long a fetched cover is remembered. Covers effectively
	// never change, but a provider can move or replace one, so this is a
	// long time rather than forever.
	hitTTL = 30 * 24 * time.Hour
	// missTTL is how long a 404 is remembered, so one missing cover on a
	// popular book doesn't mean a request to the provider per page view.
	missTTL = 24 * time.Hour

	fetchTimeout = 10 * time.Second
	maxRedirects = 3
)

// allowedTypes are the image types we serve. SVG is deliberately absent:
// the web app relays these from its own origin, so an SVG cover would be
// script running as hyllis.
var allowedTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/gif":  true,
	"image/webp": true,
	"image/avif": true,
}

// Store caches fetched covers. *RedisStore is the real one; NoopStore is
// used when no Redis is configured.
type Store interface {
	// Get returns the cached image, ErrNotFound for a remembered miss, or
	// another error (including "not cached").
	Get(ctx context.Context, key string) (*api.Image, error)
	Set(ctx context.Context, key string, img *api.Image, ttl time.Duration) error
	SetMiss(ctx context.Context, key string, ttl time.Duration) error
}

// Proxy fetches covers, with a cache in front and the guards above around
// every outbound request.
type Proxy struct {
	http   *http.Client
	store  Store
	log    *slog.Logger
	single singleflight.Group
}

// New builds a Proxy. store may be NoopStore{} to run without a cache.
func New(store Store, log *slog.Logger) *Proxy {
	return &Proxy{http: newClient(), store: store, log: log}
}

// newClient builds the HTTP client used for every outbound image fetch.
// Two things make it different from a default client: it refuses to
// connect to any address that isn't publicly routable, and it will not
// follow a redirect off HTTPS or more than a few hops.
//
// The address check sits in the dialer's Control hook, which runs after
// DNS resolution with the IP actually about to be dialled. That is the
// only place it can be correct: checking the hostname would miss a name
// that resolves to 127.0.0.1 or to Fly's private 6PN network, and the hook
// runs again for every redirect and every address in a multi-homed name.
func newClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrInvalidURL, address)
			}
			ip := net.ParseIP(host)
			if ip == nil || !publicIP(ip) {
				return fmt.Errorf("%w: refusing to connect to %s", ErrInvalidURL, address)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: fetchTimeout,
		Transport: &http.Transport{
			// No Proxy: a proxy would do the connecting, and the address
			// check above would be checking the proxy instead of the host.
			DialContext:         dialer.DialContext,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     60 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("%w: too many redirects", ErrInvalidURL)
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("%w: redirect to %s", ErrInvalidURL, req.URL.Scheme)
			}
			return nil
		},
	}
}

// publicIP reports whether ip is one we are willing to connect to: a
// globally routable address, and not any of the ranges that would let a
// crafted cover URL reach something inside our own network.
func publicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	// Carrier-grade NAT (100.64.0.0/10) is not covered by IsPrivate.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64 {
		return false
	}
	// IPv4-mapped IPv6 (::ffff:127.0.0.1) hides a v4 address the checks
	// above would otherwise read as a plain v6 one.
	if v4 := ip.To4(); v4 != nil && !ip.Equal(v4) {
		return publicIP(v4)
	}
	return true
}

// Normalize turns a provider's cover URL into the exact URL we fetch, or
// "" if we will not fetch it at all. http:// is upgraded rather than
// rejected: Google Books still hands out plain-http thumbnail links.
func Normalize(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "https":
	case "http":
		u.Scheme = "https"
	default:
		return ""
	}
	u.Fragment = ""
	return u.String()
}

// cacheKey namespaces one cover in Redis. The URL is hashed rather than
// used as-is: provider URLs are long, carry query strings, and would make
// unwieldy keys.
func cacheKey(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return "cover:v1:" + hex.EncodeToString(sum[:])
}

// Fetch returns the cover at rawURL: from the cache when it is there,
// otherwise from the provider, which is then cached. Concurrent calls for
// the same URL share one fetch.
func (p *Proxy) Fetch(ctx context.Context, rawURL string) (*api.Image, error) {
	normalized := Normalize(rawURL)
	if normalized == "" {
		return nil, ErrInvalidURL
	}
	key := cacheKey(normalized)

	if img, err := p.store.Get(ctx, key); err == nil {
		return img, nil
	} else if errors.Is(err, ErrNotFound) {
		return nil, ErrNotFound
	}

	v, err, _ := p.single.Do(key, func() (any, error) {
		img, err := p.fetch(ctx, normalized)
		if errors.Is(err, ErrNotFound) {
			if err := p.store.SetMiss(ctx, key, missTTL); err != nil {
				p.log.Warn("cover: caching miss failed", "error", err)
			}
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if len(img.Data) <= maxCachedBytes {
			if err := p.store.Set(ctx, key, img, hitTTL); err != nil {
				p.log.Warn("cover: caching image failed", "error", err)
			}
		}
		return img, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*api.Image), nil
}

func (p *Proxy) fetch(ctx context.Context, normalized string) (*api.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normalized, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("Accept", "image/*")
	// A generic client name: the providers get no say in who is reading
	// which book, which is the whole point of relaying these.
	req.Header.Set("User-Agent", "hyllis-cover/1")

	resp, err := p.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrInvalidURL) {
			return nil, ErrInvalidURL
		}
		return nil, fmt.Errorf("cover: get %s: %w", redactURL(normalized), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cover: get %s: status %d", redactURL(normalized), resp.StatusCode)
	}

	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if !allowedTypes[mediaType] {
		p.log.Info("cover: refused content type", "host", hostOf(normalized), "content_type", mediaType)
		return nil, ErrNotFound
	}

	// One byte past the cap tells us it was too big without reading it all.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cover: read %s: %w", redactURL(normalized), err)
	}
	if len(data) > maxBytes {
		p.log.Info("cover: image over size cap", "host", hostOf(normalized))
		return nil, ErrNotFound
	}
	if len(data) == 0 {
		return nil, ErrNotFound
	}

	return &api.Image{ContentType: mediaType, Data: data}, nil
}

// redactURL keeps provider URLs out of error strings and logs: they can
// carry API keys in query parameters.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "?"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "?"
	}
	return u.Host
}
