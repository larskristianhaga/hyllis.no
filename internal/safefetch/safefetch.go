// Package safefetch builds HTTP clients for fetching URLs that did not
// come from us.
//
// hyllis gets picture URLs from nine book providers and then fetches them:
// the cover relay serves them to browsers (internal/cover), and the colour
// step reads the dominant colours off them (internal/lookup). A URL out of
// someone else's JSON is exactly the input server-side request forgery
// needs — point it at http://169.254.169.254/ or at a machine on the
// private network the API runs in, and an ordinary http.Client will go and
// fetch it, with whatever reachability the server has and the user has not.
//
// A client from NewClient will not. It speaks HTTPS only, follows a few
// redirects at most, and refuses to connect to any address that is not
// publicly routable — checked after DNS resolution, so a hostname that
// resolves to a private address is caught too.
//
// It has no dependencies beyond the standard library and does no I/O of
// its own, so both callers can share it without dragging Redis or the
// book domain into each other's import graph.
package safefetch

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrRefused is what a client from NewClient fails with when it will not
// go where the URL points. It is wrapped, so test with errors.Is.
var ErrRefused = errors.New("safefetch: refused to fetch that url")

const (
	// maxRedirects is how many hops a fetch may take. Image hosts do
	// redirect — to a CDN, to a resized variant — but not many times.
	maxRedirects = 3
	// dialTimeout bounds making the connection, separately from the
	// whole-request timeout the caller passes to NewClient.
	dialTimeout = 5 * time.Second
)

// NewClient returns an http.Client that will fetch a URL from outside.
// timeout bounds the whole request, redirects and body included.
//
// The address check sits in the dialer's Control hook, which runs after
// DNS resolution with the IP actually about to be dialled. That is the
// only place it can be correct: checking the hostname would miss a name
// that resolves to 127.0.0.1 or to a private address, and the hook runs
// again for every redirect and for every address a multi-homed name
// offers.
func NewClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrRefused, address)
			}
			ip := net.ParseIP(host)
			if ip == nil || !publicIP(ip) {
				return fmt.Errorf("%w: refusing to connect to %s", ErrRefused, address)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// No Proxy: a proxy would do the connecting, and the address
			// check above would then be checking the proxy instead of the
			// host the URL names.
			DialContext:         dialer.DialContext,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     60 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("%w: too many redirects", ErrRefused)
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("%w: redirect to %s", ErrRefused, req.URL.Scheme)
			}
			return nil
		},
	}
}

// publicIP reports whether ip is one we are willing to connect to: a
// globally routable address, and none of the ranges that would let a
// crafted URL reach something inside the network we run in.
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
	// An IPv4-mapped IPv6 address (::ffff:127.0.0.1) hides a v4 address
	// that the checks above would otherwise read as a plain v6 one.
	if v4 := ip.To4(); v4 != nil && !ip.Equal(v4) {
		return publicIP(v4)
	}
	return true
}

// NormalizeHTTPS turns a URL from a provider into the exact URL to fetch,
// or "" if it is not one we will fetch at all. http:// is upgraded rather
// than rejected: Google Books still hands out plain-http thumbnail links.
// Anything else — javascript:, file:, data:, a relative path, something
// that will not parse — comes back empty.
func NormalizeHTTPS(raw string) string {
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
