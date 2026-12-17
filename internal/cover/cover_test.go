package cover

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// memStore is a Store that keeps everything in a map, so the caching
// behaviour can be asserted without Redis.
type memStore struct {
	mu     sync.Mutex
	images map[string]*api.Image
	misses map[string]bool
	sets   int
}

func newMemStore() *memStore {
	return &memStore{images: map[string]*api.Image{}, misses: map[string]bool{}}
}

func (m *memStore) Get(_ context.Context, key string) (*api.Image, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if img, ok := m.images[key]; ok {
		return img, nil
	}
	if m.misses[key] {
		return nil, ErrNotFound
	}
	return nil, errors.New("not cached")
}

func (m *memStore) Set(_ context.Context, key string, img *api.Image, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.images[key] = img
	m.sets++
	return nil
}

func (m *memStore) SetMiss(_ context.Context, key string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.misses[key] = true
	return nil
}

func TestNormalize(t *testing.T) {
	tests := map[string]string{
		"":                             "",
		"   ":                          "",
		"not a url":                    "",
		"ftp://example.com/x.jpg":      "",
		"/relative.jpg":                "",
		"https://e.com/x.jpg":          "https://e.com/x.jpg",
		"http://e.com/x.jpg":           "https://e.com/x.jpg",
		"https://e.com/x.jpg#fragment": "https://e.com/x.jpg",
		"https://e.com/x.jpg?zoom=2":   "https://e.com/x.jpg?zoom=2",
	}
	for in, want := range tests {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublicIP(t *testing.T) {
	// Everything a crafted cover URL might use to reach inside the
	// network it runs in has to be refused.
	for _, addr := range []string{
		"127.0.0.1", "0.0.0.0", "10.1.2.3", "172.16.0.1", "192.168.1.1",
		"169.254.169.254",                      // cloud metadata
		"100.64.0.1",                           // carrier-grade NAT
		"::1", "fd00::1", "fe80::1", "fdaa::3", // Fly's own 6PN
		"::ffff:127.0.0.1", // v4-mapped loopback
		"224.0.0.1",
	} {
		if publicIP(net.ParseIP(addr)) {
			t.Errorf("publicIP(%s) = true, want false", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1", "142.250.74.78", "2606:4700::1111"} {
		if !publicIP(net.ParseIP(addr)) {
			t.Errorf("publicIP(%s) = false, want true", addr)
		}
	}
}

// The dialler refuses private addresses, so a URL pointing at something
// inside the network fails even though the host resolves.
func TestFetchRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request reached a loopback server")
	}))
	defer srv.Close()

	p := New(newMemStore(), discard())
	// httptest listens on 127.0.0.1; https:// is what Normalize produces.
	_, err := p.Fetch(context.Background(), "https://"+srv.Listener.Addr().String()+"/x.jpg")
	if err == nil {
		t.Fatal("fetching a loopback address must fail")
	}
}

func TestFetchInvalidURL(t *testing.T) {
	p := New(newMemStore(), discard())
	for _, raw := range []string{"", "javascript:alert(1)", "file:///etc/passwd", "not a url"} {
		if _, err := p.Fetch(context.Background(), raw); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("Fetch(%q) err = %v, want ErrInvalidURL", raw, err)
		}
	}
}

// newProxyAgainst builds a Proxy that reaches srv, which must be a TLS
// test server so the https-only rule still holds. The real dialler refuses
// loopback, which is exactly where httptest lives, so it is swapped for
// one that always connects to srv; every other guard stays in place.
func newProxyAgainst(t *testing.T, srv *httptest.Server, store Store) *Proxy {
	t.Helper()
	p := New(store, discard())
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	p.http.Transport = tr
	return p
}

// testHost is what the URLs in these tests use: httptest's own certificate
// is issued for example.com, and the https-only rule means the request has
// to pass certificate verification like any other.
const testHost = "https://example.com"

func TestFetchServesAndCaches(t *testing.T) {
	var hits int
	png := []byte("\x89PNG\r\n\x1a\nfake")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/cover.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(png)
		case "/missing.png":
			w.WriteHeader(http.StatusNotFound)
		case "/page.html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		case "/evil.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg onload="alert(1)"/>`))
		case "/huge.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(make([]byte, maxBytes+10))
		}
	}))
	defer srv.Close()

	store := newMemStore()
	p := newProxyAgainst(t, srv, store)
	ctx := context.Background()

	img, err := p.Fetch(ctx, testHost+"/cover.png")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if img.ContentType != "image/png" || string(img.Data) != string(png) {
		t.Fatalf("Fetch = %q, %q", img.ContentType, img.Data)
	}

	// Second call is served from the cache, without touching the provider.
	before := hits
	if _, err := p.Fetch(ctx, testHost+"/cover.png"); err != nil {
		t.Fatalf("cached Fetch: %v", err)
	}
	if hits != before {
		t.Errorf("a cached cover still hit the provider (%d → %d)", before, hits)
	}

	// A 404 is remembered too, so a coverless book doesn't mean a request
	// per page view.
	if _, err := p.Fetch(ctx, testHost+"/missing.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing cover err = %v, want ErrNotFound", err)
	}
	before = hits
	if _, err := p.Fetch(ctx, testHost+"/missing.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remembered miss err = %v, want ErrNotFound", err)
	}
	if hits != before {
		t.Errorf("a remembered miss still hit the provider (%d → %d)", before, hits)
	}

	// Anything that isn't a raster image we serve is treated as no image.
	// SVG above all: these are served back from hyllis' own origin, so an
	// SVG cover would be script running as us.
	for _, path := range []string{"/page.html", "/evil.svg", "/huge.png"} {
		if _, err := p.Fetch(ctx, testHost+path); !errors.Is(err, ErrNotFound) {
			t.Errorf("Fetch(%s) err = %v, want ErrNotFound", path, err)
		}
	}
}

// Many readers opening the same book at once must cost one fetch.
func TestFetchSharesConcurrentFetches(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		<-release
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte("jpeg"))
	}))
	defer srv.Close()

	p := newProxyAgainst(t, srv, newMemStore())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Fetch(context.Background(), testHost+"/same.jpg"); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Errorf("8 concurrent fetches of one cover made %d requests, want 1", hits)
	}
}

// Provider URLs can carry API keys, so they must not end up in logs.
func TestRedactURL(t *testing.T) {
	got := redactURL("https://www.googleapis.com/books/x.jpg?key=secret&zoom=2")
	if strings.Contains(got, "secret") {
		t.Errorf("redactURL leaked the query: %q", got)
	}
	if got != "https://www.googleapis.com/books/x.jpg" {
		t.Errorf("redactURL = %q", got)
	}
}
