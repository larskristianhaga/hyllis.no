package safefetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNormalizeHTTPS(t *testing.T) {
	tests := map[string]string{
		"":                             "",
		"   ":                          "",
		"not a url":                    "",
		"/relative.jpg":                "",
		"ftp://example.com/x.jpg":      "",
		"file:///etc/passwd":           "",
		"javascript:alert(1)":          "",
		"data:image/png;base64,AAAA":   "",
		"https://e.com/x.jpg":          "https://e.com/x.jpg",
		"http://e.com/x.jpg":           "https://e.com/x.jpg",
		"https://e.com/x.jpg#fragment": "https://e.com/x.jpg",
		"https://e.com/x.jpg?zoom=2":   "https://e.com/x.jpg?zoom=2",
	}
	for in, want := range tests {
		if got := NormalizeHTTPS(in); got != want {
			t.Errorf("NormalizeHTTPS(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublicIP(t *testing.T) {
	// Everything a crafted URL might use to reach inside the network we
	// run in has to be refused.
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

// The check lives in the dialler, so a hostname that resolves to a private
// address is refused too — not just a URL with the address written in it.
func TestClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a request reached a loopback server")
	}))
	defer srv.Close()

	// localhost resolves to 127.0.0.1, so the URL names a name, not an
	// address, and is still refused.
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(5 * time.Second)
	for _, target := range []string{
		"https://" + srv.Listener.Addr().String() + "/x",
		"https://localhost:" + port + "/x",
	} {
		resp, err := c.Get(target)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("Get(%s) succeeded, want a refusal", target)
		}
		if !errors.Is(err, ErrRefused) {
			t.Errorf("Get(%s) err = %v, want ErrRefused", target, err)
		}
	}
}

// A redirect is re-checked: a public host may not bounce the request onto
// a private address or off HTTPS.
func TestClientRefusesRedirectsItShouldNot(t *testing.T) {
	var target string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		t.Errorf("followed the redirect to %s", r.URL.Path)
	}))
	defer srv.Close()

	// Reach the test server past the loopback rule, leaving the redirect
	// policy and the scheme check in place — that is what is under test.
	c := NewClient(5 * time.Second)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	c.Transport = tr

	for _, to := range []string{
		"http://example.com/plain",       // off HTTPS
		"http://169.254.169.254/latest/", // and at the metadata service
	} {
		target = to
		resp, err := c.Get("https://example.com/start")
		if err == nil {
			resp.Body.Close()
			t.Fatalf("redirect to %s was followed", to)
		}
		if !errors.Is(err, ErrRefused) {
			t.Errorf("redirect to %s: err = %v, want ErrRefused", to, err)
		}
	}
}
