package web

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

func TestPageTitle(t *testing.T) {
	if got := pageTitle("home", nil); !strings.HasPrefix(got, "hyllis") {
		t.Errorf("home title = %q, want it to start with %q", got, "hyllis")
	}
	if got, want := pageTitle("library", nil), "Bibliotek – hyllis"; got != want {
		t.Errorf("library title = %q, want %q", got, want)
	}
	if got, want := pageTitle("book_detail", titled("Sult")), "Sult – hyllis"; got != want {
		t.Errorf("Titled title = %q, want %q", got, want)
	}
}

type titled string

func (t titled) PageTitle() string { return string(t) }

func TestIsActive(t *testing.T) {
	tests := []struct {
		path     string
		prefixes []string
		want     bool
	}{
		{"/", []string{"/"}, true},
		{"/scan", []string{"/"}, false},
		{"/library", []string{"/library", "/books"}, true},
		{"/books/abc", []string{"/library", "/books"}, true},
		{"/library-x", []string{"/library"}, false},
	}
	for _, tt := range tests {
		if got := isActive(tt.path, tt.prefixes...); got != tt.want {
			t.Errorf("isActive(%q, %v) = %v, want %v", tt.path, tt.prefixes, got, tt.want)
		}
	}
}

func TestCoverURL(t *testing.T) {
	if got := coverURL(""); got != "" {
		t.Errorf("coverURL(\"\") = %q, want empty", got)
	}
	if got := coverURL("   "); got != "" {
		t.Errorf("coverURL(blank) = %q, want empty", got)
	}
	// http is upgraded before relaying, and the whole URL is one escaped
	// query value so a cover link with its own query survives.
	want := "/covers?url=https%3A%2F%2Fbooks.google.com%2Fx.jpg%3Fid%3D1%26zoom%3D2"
	if got := coverURL("http://books.google.com/x.jpg?id=1&zoom=2"); got != want {
		t.Errorf("coverURL = %q, want %q", got, want)
	}
}

func TestHTTPSURL(t *testing.T) {
	if got, want := httpsURL("http://books.google.com/x.jpg"), "https://books.google.com/x.jpg"; got != want {
		t.Errorf("httpsURL = %q, want %q", got, want)
	}
	if got, want := httpsURL("https://a/b"), "https://a/b"; got != want {
		t.Errorf("httpsURL = %q, want %q", got, want)
	}
}

func TestLanguageLabel(t *testing.T) {
	tests := map[string]string{
		"":        "",
		"nb":      "Norsk (bokmål)",
		"NOB":     "Norsk (bokmål)",
		"eng":     "Engelsk",
		"Bokmål":  "Norsk (bokmål)",
		"klingon": "Klingon",
	}
	for in, want := range tests {
		if got := languageLabel(in); got != want {
			t.Errorf("languageLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestTemplatesParseAndRender catches template syntax/field mistakes, which
// would otherwise only surface at request time.
func TestTemplatesParseAndRender(t *testing.T) {
	rd, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	search := map[string]any{
		"Books": nil, "Query": "", "Field": "all", "Status": "", "Sort": "new",
		"Total": 0, "Matches": 0, "NextURL": "",
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/library", nil)
	req.Host = "hyllis.no"
	req.Header.Set("X-Forwarded-Proto", "https")
	if err := rd.Page(rec, req, "library", search); err != nil {
		t.Fatalf("render library page: %v", err)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<title>Bibliotek – hyllis</title>", "Hopp til innhold",
		"/static/css/styles.css?v=", "/static/js/htmx.min.js?v=",
		// Sharing tags need absolute URLs, built from the request.
		`<meta property="og:image" content="https://hyllis.no/static/og.png?v=`,
		`<meta property="og:url" content="https://hyllis.no/library">`,
		`<link rel="canonical" href="https://hyllis.no/library">`,
		`<meta name="twitter:card" content="summary_large_image">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("library page missing %q", want)
		}
	}
	// No page may pull a script off someone else's server: the CSP
	// (webapp.contentSecurityPolicy) allows 'self' and nothing more.
	if strings.Contains(body, "<script src=\"http") {
		t.Errorf("library page loads a script from another origin: %s", body)
	}

	rec = httptest.NewRecorder()
	if err := rd.Partial(rec, "entry-details", map[string]any{
		"ID": "e1", "Status": "read", "Notes": "n", "Saved": true, "Error": "",
	}); err != nil {
		t.Fatalf("render entry-details: %v", err)
	}
	if !strings.Contains(rec.Body.String(), `<option value="read" selected>`) {
		t.Errorf("entry-details did not preselect the status: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	if err := rd.Partial(rec, "import-result", map[string]any{"Added": 2, "Existing": 1, "Skipped": 0}); err != nil {
		t.Fatalf("render import-result: %v", err)
	}

	// A book with every field set must show every field: the detail page
	// is the only place most of them are ever rendered.
	rec = httptest.NewRecorder()
	full := &book.Book{
		ID: "e1", ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun",
		Publisher: "Gyldendal", Year: 1890, Language: "nob", Pages: 240,
		Format: book.FormatInnbundet, CoverURL: "https://example.com/f.jpg",
		BackCoverURL: "https://example.com/b.jpg",
		Categories:   []string{"Skjønnlitteratur", "Klassikere"},
		Source:       "nb",
	}
	if err := rd.Partial(rec, "book-detail", full); err != nil {
		t.Fatalf("render book-detail: %v", err)
	}
	body = rec.Body.String()
	for _, want := range []string{
		"Gyldendal", "1890", "Norsk (bokmål)", "240", "Innbundet",
		"9788202000001", "Nasjonalbiblioteket", "Skjønnlitteratur",
		"Klassikere", "Baksiden",
		// Covers go through our own origin, never straight to the provider.
		"/covers?url=https%3A%2F%2Fexample.com%2Fb.jpg",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("book-detail missing %q", want)
		}
	}

	// An empty book must not render empty rows for the fields it lacks.
	rec = httptest.NewRecorder()
	if err := rd.Partial(rec, "book-detail", &book.Book{ID: "e2", ISBN: "9788202000002", Title: "T", Author: "A", Source: "manual"}); err != nil {
		t.Fatalf("render sparse book-detail: %v", err)
	}
	for _, unwanted := range []string{"Forlag", "Utgitt", "Språk", "Sider", "Innbinding", "Kategorier", "Baksiden"} {
		if strings.Contains(rec.Body.String(), unwanted) {
			t.Errorf("sparse book-detail should not mention %q", unwanted)
		}
	}
}

// TestBodySwappingRequestsGetTheWholeDocument covers the two htmx requests
// that must not be answered with a bare fragment, because htmx swaps both
// into the <body>: an hx-boost'ed navigation, and a history restore after
// Back or Forward when htmx's own cache missed. Both need the header, the
// navigation and a fresh <title> — htmx picks the title out of the response
// itself, so a fragment leaves the previous page's title in the tab. A
// plain HX-Request (an hx-get for a fragment) still gets just the page
// content.
func TestBodySwappingRequestsGetTheWholeDocument(t *testing.T) {
	rd, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	data := map[string]any{"Books": nil, "Quip": map[string]any{}, "Name": ""}

	// htmx marks a restore with HX-History-Restore-Request, and (with
	// historyRestoreAsHxRequest, which is on by default) HX-Request on top
	// of it — but never HX-Boosted.
	swaps := map[string]map[string]string{
		"boosted navigation": {"HX-Request": "true", "HX-Boosted": "true"},
		"history restore":    {"HX-Request": "true", "HX-History-Restore-Request": "true"},
	}
	for name, headers := range swaps {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if err := rd.Page(rec, req, "home", data); err != nil {
			t.Fatalf("render home for %s: %v", name, err)
		}
		for _, want := range []string{"<title>", "Hovednavigasjon", "site-header"} {
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s is missing %q — a body swap needs the whole document", name, want)
			}
		}
	}

	fragment := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("HX-Request", "true")
	if err := rd.Page(fragment, req, "home", data); err != nil {
		t.Fatalf("render htmx home: %v", err)
	}
	if strings.Contains(fragment.Body.String(), "Hovednavigasjon") {
		t.Error("a plain htmx request should still get the page content only")
	}
}
