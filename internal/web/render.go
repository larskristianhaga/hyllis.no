// Package web embeds and renders the HTML templates and static assets
// (CSS/JS) served by the application.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
)

//go:embed templates
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

// pageNames lists every page template under templates/pages that the
// Renderer parses at startup, keyed by the name handlers pass to Page.
var pageNames = []string{
	"home",
	"scan",
	"library",
	"shelves",
	"book_detail",
	"login",
	"register",
	"admin",
	"not_found",
}

// pageTitles are the per-page <title>s (before the " – hyllis" suffix).
// Pages whose title depends on their data implement Titled instead.
var pageTitles = map[string]string{
	"scan":      "Skann bok",
	"library":   "Bibliotek",
	"shelves":   "Bokhyller",
	"login":     "Logg inn",
	"register":  "Registrer deg",
	"admin":     "Admin",
	"not_found": "Fant ikke siden",
}

// Titled can be implemented by a page's data to override pageTitles, e.g.
// to use a book's title as the page title.
type Titled interface {
	PageTitle() string
}

const siteName = "hyllis"

// pageTitle builds the full <title> for a page.
func pageTitle(name string, data any) string {
	title := pageTitles[name]
	if t, ok := data.(Titled); ok {
		title = t.PageTitle()
	}
	if title == "" {
		return siteName + " – skann, lagre og finn bøkene dine"
	}
	return title + " – " + siteName
}

// isActive reports whether the request path belongs to a nav item: "/"
// matches only the exact root, any other prefix matches itself and its
// sub-paths.
func isActive(path string, prefixes ...string) bool {
	for _, p := range prefixes {
		if p == "/" {
			if path == "/" {
				return true
			}
			continue
		}
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// httpsURL upgrades http:// URLs (metadata sources such as Google Books
// still return plain-http cover links) so covers aren't blocked as mixed
// content.
func httpsURL(u string) string {
	if rest, ok := strings.CutPrefix(u, "http://"); ok {
		return "https://" + rest
	}
	return u
}

// coverURL turns a provider's cover link into one on our own origin, which
// relays the image (webapp.cover → the lookup API → the provider). No
// <img> may point straight at a bookshop: that would tell nine of them the
// time, the IP and the exact book of everyone looking at their own shelf,
// and the CSP (img-src 'self') blocks it anyway.
func coverURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return "/covers?url=" + url.QueryEscape(httpsURL(raw))
}

// assetVersion hashes every embedded static file so asset URLs change
// exactly when their content does (and can then be cached "immutable").
func assetVersion() string {
	h := sha256.New()
	_ = fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := staticFS.ReadFile(path)
		if err != nil {
			return err
		}
		h.Write([]byte(path))
		h.Write(data)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func newFuncMap(version string) template.FuncMap {
	return template.FuncMap{
		"initial":       initial,
		"sourceLabel":   sourceLabel,
		"formatLabel":   formatLabel,
		"languageLabel": languageLabel,
		"statusLabel":   statusLabel,
		"isActive":      isActive,
		"cover":         coverURL,
		// asset returns a cache-busted /static URL, e.g.
		// {{asset "css/styles.css"}} -> /static/css/styles.css?v=<hash>.
		"asset": func(path string) string {
			return "/static/" + path + "?v=" + version
		},
	}
}

// initial returns an uppercased, one-character placeholder used for the
// text-only book cover shown in cards and detail views.
func initial(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "?"
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0]))
}

// sourceLabels maps book.Book.Source values (as stored, per CLAUDE.md's
// "kilde" field) to the human-readable names shown in the UI.
var sourceLabels = map[string]string{
	"google_books":   "Google Books",
	"open_library":   "Open Library",
	"nb":             "Nasjonalbiblioteket",
	"bibliotekenes":  "Bibliotekenes",
	"norli":          "Norli",
	"ark":            "ARK Bokhandel",
	"platekompaniet": "Platekompaniet",
	"boktyven":       "Boktyven",
	"cappelen_damm":  "Cappelen Damm",
	"manual":         "Manuelt registrert",
}

// sourceLabel returns the full display name for a book's source. Unknown
// values are returned unchanged so the field never renders empty.
func sourceLabel(source string) string {
	if label, ok := sourceLabels[source]; ok {
		return label
	}
	return source
}

// formatLabels maps book.Book.Format's canonical values to the Norwegian
// binding names shown in the UI.
var formatLabels = map[string]string{
	book.FormatPocket:     "Pocket",
	book.FormatHeftet:     "Heftet",
	book.FormatFleksibind: "Fleksibind",
	book.FormatKartonert:  "Kartonert",
	book.FormatInnbundet:  "Innbundet",
	book.FormatSpiral:     "Spiral",
}

// formatLabel returns the binding's display name, or "" when no provider
// told us what the binding is.
func formatLabel(format string) string { return formatLabels[format] }

// statusLabels name the reading statuses a book card marks. Unread is
// deliberately absent: it is the status a book is added with, so labelling
// it would put a badge on nearly every card and tell the reader nothing.
var statusLabels = map[string]string{
	library.StatusReading: "Leser nå",
	library.StatusRead:    "Lest",
}

// statusLabel returns the badge text for a reading status, or "" for one
// that gets no badge.
func statusLabel(status string) string { return statusLabels[status] }

// Renderer renders full pages (wrapped in the shared layout) and standalone
// HTMX partials from the embedded templates.
type Renderer struct {
	pages    map[string]*template.Template
	partials *template.Template
	// version is assetVersion()'s content hash, kept so absolute asset
	// URLs (the link preview image) can be built outside the templates.
	version string
}

// New parses all templates and returns a ready-to-use Renderer.
func New() (*Renderer, error) {
	version := assetVersion()
	base, err := template.New("base").Funcs(newFuncMap(version)).ParseFS(templatesFS, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse partials: %w", err)
	}

	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		clone, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone base template for page %q: %w", name, err)
		}
		clone, err = clone.ParseFS(templatesFS, "templates/layout.html", "templates/pages/"+name+".html")
		if err != nil {
			return nil, fmt.Errorf("parse page %q: %w", name, err)
		}
		pages[name] = clone
	}

	return &Renderer{pages: pages, partials: base, version: version}, nil
}

// isHTMXRequest reports whether r was issued by htmx (hx-get/hx-post/htmx.ajax
// etc.), identified by the HX-Request request header htmx sets on every
// request it makes.
func isHTMXRequest(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

// isBoostedRequest reports whether r is a navigation from an hx-boost'ed
// link (see layout.html) rather than a request for a fragment. htmx marks
// those with HX-Boosted on top of HX-Request, and swaps the response into
// the <body> — so unlike every other htmx request, a boosted one wants the
// whole document, header and <title> included. Without this distinction a
// boosted click would replace the page with its bare content and leave the
// navigation behind.
func isBoostedRequest(r *http.Request) bool {
	return r.Header.Get("HX-Boosted") == "true"
}

// isHistoryRestoreRequest reports whether r is htmx putting a page back
// after Back or Forward, because its own history cache (localStorage, ten
// pages) didn't have it. htmx marks those with HX-History-Restore-Request
// and — with historyRestoreAsHxRequest on, as it is by default — with
// HX-Request too, but never with HX-Boosted. It then swaps the answer into
// the <body> exactly like a boosted navigation, so it needs the whole
// document: answered with a bare fragment, the page comes back without its
// header and with the previous page's <title> left in the tab.
func isHistoryRestoreRequest(r *http.Request) bool {
	return r.Header.Get("HX-History-Restore-Request") == "true"
}

// wantsWholeDocument reports whether r must be answered with the full HTML5
// document rather than just the page's content: every plain request, plus
// the two kinds of htmx request that swap the <body> (a boosted navigation
// and a history restore).
func wantsWholeDocument(r *http.Request) bool {
	return !isHTMXRequest(r) || isBoostedRequest(r) || isHistoryRestoreRequest(r)
}

// Page renders the named page with a 200 status. Plain requests, boosted
// navigations and history restores get the full HTML5 document (layout +
// page content); other HTMX requests (HX-Request header present) get just
// the page's inner content, without the surrounding <html>/<head>/nav
// shell, so htmx can swap it into the DOM.
func (rd *Renderer) Page(w http.ResponseWriter, r *http.Request, name string, data any) error {
	return rd.PageWithStatus(w, r, name, http.StatusOK, data)
}

// layoutData wraps a page's own data with the auth state layout.html needs
// to decide whether to show the login/register links or a logout button —
// kept separate from every page's data struct so handlers don't each need
// their own Authenticated field (see homeData's, which predates this and is
// now redundant but harmless).
type layoutData struct {
	Authenticated bool
	Title         string
	// Path is the request path, used to mark the active nav item.
	Path string
	// CanonicalURL and OGImage are absolute URLs for the sharing tags.
	// They are built from the request rather than a configured domain, so
	// a link shared from hyllis.no, from the fly.dev address or from a
	// laptop all preview correctly. Both are "" when the request carries
	// no Host, which only happens in tests.
	CanonicalURL string
	OGImage      string
	Page         any
}

// requestOrigin is the absolute "scheme://host" the browser used to reach
// us. Fly terminates TLS at its proxy and forwards plain HTTP, so the
// scheme comes from X-Forwarded-Proto when there is no local TLS.
func requestOrigin(r *http.Request) string {
	if r.Host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// PageWithStatus renders the named page like Page, but with an explicit
// status code (e.g. 404 for a missing book). The status must be set before
// any header is written, so callers should not call w.WriteHeader
// themselves — pass the status here instead.
func (rd *Renderer) PageWithStatus(w http.ResponseWriter, r *http.Request, name string, status int, data any) error {
	tmpl, ok := rd.pages[name]
	if !ok {
		return fmt.Errorf("unknown page %q", name)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)

	if !wantsWholeDocument(r) {
		return tmpl.ExecuteTemplate(w, "page", data)
	}
	_, authenticated := auth.UserFromContext(r.Context())
	ld := layoutData{
		Authenticated: authenticated,
		Title:         pageTitle(name, data),
		Path:          r.URL.Path,
		Page:          data,
	}
	if origin := requestOrigin(r); origin != "" {
		ld.CanonicalURL = origin + r.URL.Path
		ld.OGImage = origin + "/static/og.png?v=" + rd.version
	}
	return tmpl.ExecuteTemplate(w, "layout", ld)
}

// Partial renders the named partial directly, with no layout wrapper. It is
// used by HTMX endpoints that always return a fragment (scan lookups,
// library search, etc.), regardless of the HX-Request header.
func (rd *Renderer) Partial(w http.ResponseWriter, name string, data any) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return rd.partials.ExecuteTemplate(w, name, data)
}

// StaticFS returns the embedded static assets (CSS/JS), rooted so paths
// don't include the "static/" prefix, ready to be served over HTTP.
func (rd *Renderer) StaticFS() fs.FS {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		// staticFS is embedded at compile time with a "static" directory
		// present, so this can't fail in practice.
		panic(err)
	}
	return sub
}

// languageLabels maps the language values providers report to Norwegian
// display names. Providers disagree on the vocabulary — Google Books sends
// ISO 639-1 ("no", "en"), NB and Open Library the three-letter ISO 639-2
// codes ("nob", "eng"), and the Norwegian bookshops their own words
// ("Bokmål") — so the map holds every spelling we have seen for a language
// rather than one canonical code per language.
var languageLabels = map[string]string{
	"no": "Norsk", "nor": "Norsk", "norsk": "Norsk",
	"nb": "Norsk (bokmål)", "nob": "Norsk (bokmål)", "bokmål": "Norsk (bokmål)", "bokmal": "Norsk (bokmål)",
	"nn": "Norsk (nynorsk)", "nno": "Norsk (nynorsk)", "nynorsk": "Norsk (nynorsk)",
	"en": "Engelsk", "eng": "Engelsk", "english": "Engelsk",
	"da": "Dansk", "dan": "Dansk",
	"sv": "Svensk", "swe": "Svensk",
	"is": "Islandsk", "isl": "Islandsk", "ice": "Islandsk",
	"fi": "Finsk", "fin": "Finsk",
	"de": "Tysk", "ger": "Tysk", "deu": "Tysk",
	"fr": "Fransk", "fre": "Fransk", "fra": "Fransk",
	"es": "Spansk", "spa": "Spansk",
	"it": "Italiensk", "ita": "Italiensk",
	"nl": "Nederlandsk", "dut": "Nederlandsk", "nld": "Nederlandsk",
	"pl": "Polsk", "pol": "Polsk",
	"ru": "Russisk", "rus": "Russisk",
	"se": "Nordsamisk", "sme": "Nordsamisk",
	"la": "Latin", "lat": "Latin",
	"mul": "Flere språk",
}

// languageLabel returns a reader-friendly name for a book's language. An
// unknown value is passed through with its first letter capitalised: it is
// more likely to be a provider's own word for a language we have no code
// for than noise, and showing it beats hiding the field.
func languageLabel(language string) string {
	language = strings.TrimSpace(language)
	if language == "" {
		return ""
	}
	if label, ok := languageLabels[strings.ToLower(language)]; ok {
		return label
	}
	r := []rune(language)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
