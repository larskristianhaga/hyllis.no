package webapp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/apiserver"
	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/cover"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/lookup"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/user"
	"github.com/larskristianhaga/hyllis.no/internal/web"
)

type stubVerifier struct{}

func (stubVerifier) Verify(token string) (auth.Claims, error) {
	if token != "tok" {
		return auth.Claims{}, errors.New("bad token")
	}
	return auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u1"}, Email: "u1@example.com"}, nil
}

type stubResolver struct{}

func (stubResolver) Resolve(_ context.Context, isbn string) (*book.Book, error) {
	if isbn == "9788202000001" {
		return &book.Book{ISBN: isbn, Title: "Sult", Author: "Knut Hamsun", Source: "nb"}, nil
	}
	if isbn == "9788202000002" {
		return &book.Book{ISBN: isbn, Title: "Markens grøde", Author: "Knut Hamsun", CoverURL: "https://c/mg.jpg", Source: "nb"}, nil
	}
	return nil, lookup.ErrNotFound
}

// newStack runs a real lookup API server and returns web handlers that
// call it over HTTP for lookups and use an in-memory shelf for everything
// else — the same wiring as production, minus Postgres and Supabase.
func newStack(t *testing.T) *handlers {
	t.Helper()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(apiserver.Handler(apiserver.Deps{
		Lookup: stubResolver{},
		Log:    discard,
	}))
	t.Cleanup(srv.Close)

	render, err := web.New()
	if err != nil {
		t.Fatal(err)
	}
	shelfSvc := shelf.NewService(book.NewMemoryRepository(nil), library.NewMemoryRepository(), library.NewMemoryShelfRepository(), user.NewMemoryRepository(), discard)
	return newHandlers(render, shelfSvc, api.NewClient(srv.URL), nil, nil, discard)
}

// newAdminStack is newStack with u1@example.com on the admin allowlist.
func newAdminStack(t *testing.T) *handlers {
	t.Helper()
	h := newStack(t)
	h.admins = ParseAdmins("U1@Example.com")
	return h
}

// call runs handler h for an authenticated request.
func call(h http.HandlerFunc, method, target string, form url.Values, pathID string) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, target, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if pathID != "" {
		r.SetPathValue("id", pathID)
	}
	claims, _ := stubVerifier{}.Verify("tok")
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func TestWebAppWithLookupAPI(t *testing.T) {
	h := newStack(t)

	// Unknown ISBN → manual-entry form.
	rec := call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"9780000000000"}}, "")
	if !strings.Contains(rec.Body.String(), "books/manual") {
		t.Fatalf("unknown isbn should render manual form, got: %s", rec.Body.String())
	}

	// Known ISBN → preview, not saved yet.
	rec = call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"9788202000001"}}, "")
	if !strings.Contains(rec.Body.String(), "Sult") || !strings.Contains(rec.Body.String(), "books/confirm") {
		t.Fatalf("known isbn should render preview, got: %s", rec.Body.String())
	}
	if rec := call(h.librarySearch, "GET", "/books/search", nil, ""); strings.Contains(rec.Body.String(), "Sult") {
		t.Fatal("preview must not save the book")
	}

	// Confirm → saved.
	rec = call(h.confirmSubmit, "POST", "/books/confirm", url.Values{
		"isbn": {"9788202000001"}, "title": {"Sult"}, "author": {"Knut Hamsun"}, "source": {"nb"},
	}, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Sult") {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}

	// Scanning it again says it's already there.
	rec = call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"9788202000001"}}, "")
	if strings.Contains(rec.Body.String(), "books/confirm") {
		t.Fatalf("owned book should not render a preview again: %s", rec.Body.String())
	}

	// Manual entry.
	rec = call(h.manualSubmit, "POST", "/books/manual", url.Values{
		"isbn": {"9780000000000"}, "title": {"Egen bok"}, "author": {"Meg"},
	}, "")
	if !strings.Contains(rec.Body.String(), "Egen bok") {
		t.Fatalf("manual: %s", rec.Body.String())
	}

	// Library page lists both; search narrows.
	rec = call(h.libraryPage, "GET", "/library", nil, "")
	if body := rec.Body.String(); !strings.Contains(body, "Sult") || !strings.Contains(body, "Egen bok") {
		t.Fatalf("library page missing books: %s", body)
	}
	rec = call(h.librarySearch, "GET", "/books/search?q=hamsun", nil, "")
	if body := rec.Body.String(); !strings.Contains(body, "Sult") || strings.Contains(body, "Egen bok") {
		t.Fatalf("search should match only Sult: %s", body)
	}

	// Find the entry id via the shelf.
	it, err := h.shelf.GetByISBN(context.Background(), "u1", "9788202000001")
	if err != nil {
		t.Fatal(err)
	}

	rec = call(h.bookDetail, "GET", "/books/"+it.ID, nil, it.ID)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Sult") {
		t.Fatalf("detail: %d", rec.Code)
	}
	if rec := call(h.bookDetail, "GET", "/books/nope", nil, "nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing detail: %d", rec.Code)
	}

	rec = call(h.bookUpdate, "PATCH", "/books/"+it.ID, url.Values{"status": {"read"}, "notes": {"Fin"}}, it.ID)
	if !strings.Contains(rec.Body.String(), "Fin") {
		t.Fatalf("update: %s", rec.Body.String())
	}
	rec = call(h.bookUpdate, "PATCH", "/books/"+it.ID, url.Values{"status": {"bogus"}}, it.ID)
	if !strings.Contains(rec.Body.String(), "Ugyldig lesestatus") {
		t.Fatalf("invalid update should show error: %s", rec.Body.String())
	}

	// Export contains both books.
	rec = call(h.libraryExport, "GET", "/library/export.csv", nil, "")
	csvData := rec.Body.String()
	if !strings.Contains(csvData, "9788202000001") || !strings.Contains(csvData, "Fin") {
		t.Fatalf("export: %s", csvData)
	}

	// Delete.
	r := httptest.NewRequest("DELETE", "/books/"+it.ID, nil)
	r.Header.Set("HX-Request", "true")
	r.SetPathValue("id", it.ID)
	claims, _ := stubVerifier{}.Verify("tok")
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	del := httptest.NewRecorder()
	h.bookDelete(del, r)
	if del.Code != http.StatusNoContent || del.Header().Get("HX-Redirect") != "/library" {
		t.Fatalf("delete: %d %v", del.Code, del.Header())
	}

	// Re-import the export: Sult comes back, Egen bok already exists.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "x.csv")
	io.WriteString(fw, strings.TrimPrefix(csvData, "\ufeff"))
	mw.Close()
	r = httptest.NewRequest("POST", "/library/import", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	imp := httptest.NewRecorder()
	h.libraryImport(imp, r)
	res, err := h.shelf.List(context.Background(), "u1", shelf.ListOptions{PerPage: -1})
	if err != nil || res.Total != 2 {
		t.Fatalf("after import total = %+v, %v; body: %s", res, err, imp.Body.String())
	}
	back, err := h.shelf.GetByISBN(context.Background(), "u1", "9788202000001")
	if err != nil || back.Status != library.StatusRead || back.Notes != "Fin" {
		t.Fatalf("re-imported entry = %+v, %v", back, err)
	}
}

// warmSpy records Warm calls; lookups are not used by the scan page.
type warmSpy struct{ warmed chan struct{} }

func (warmSpy) Lookup(context.Context, string) (*book.Book, error) {
	return nil, errors.New("not used")
}

func (warmSpy) Cover(context.Context, string) (*api.Image, error) {
	return nil, errors.New("not used")
}

func (s warmSpy) Warm(context.Context) error {
	s.warmed <- struct{}{}
	return nil
}

func TestScanPageWarmsLookupAPI(t *testing.T) {
	h := newStack(t)
	spy := warmSpy{warmed: make(chan struct{}, 1)}
	h.lookup = spy

	rec := call(h.scanPage, "GET", "/scan", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("scan page: %d", rec.Code)
	}
	select {
	case <-spy.warmed:
	case <-time.After(2 * time.Second):
		t.Fatal("opening the scan page should wake the lookup API")
	}
}

// TestScanLogFlow covers the /scan page's log rows: auto-add saves at once,
// a rescan says the book is owned, "Angre" removes it in place (no
// redirect), and an incomplete manual form keeps what was typed.
func TestScanLogFlow(t *testing.T) {
	h := newStack(t)

	rec := call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"9788202000001"}, "auto": {"true"}}, "")
	if body := rec.Body.String(); !strings.Contains(body, `data-state="added"`) || !strings.Contains(body, "?from=scan") {
		t.Fatalf("auto scan should add the book with an undo button: %s", body)
	}

	rec = call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"9788202000001"}, "auto": {"true"}}, "")
	if !strings.Contains(rec.Body.String(), `data-state="owned"`) {
		t.Fatalf("rescan should say owned: %s", rec.Body.String())
	}

	it, err := h.shelf.GetByISBN(context.Background(), "u1", "9788202000001")
	if err != nil {
		t.Fatal(err)
	}
	rec = call(h.bookDelete, "DELETE", "/books/"+it.ID+"?from=scan", nil, it.ID)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "" || !strings.Contains(rec.Body.String(), `data-state="removed"`) {
		t.Fatalf("undo from scan: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if _, err := h.shelf.GetByISBN(context.Background(), "u1", "9788202000001"); err == nil {
		t.Fatal("undo should delete the entry")
	}

	rec = call(h.manualSubmit, "POST", "/books/manual", url.Values{"isbn": {"9780000000000"}, "title": {"Halv"}}, "")
	if body := rec.Body.String(); !strings.Contains(body, `data-state="not_found"`) || !strings.Contains(body, `value="Halv"`) {
		t.Fatalf("incomplete manual form should keep input: %s", body)
	}

	rec = call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {"123"}}, "")
	if !strings.Contains(rec.Body.String(), `data-state="error"`) {
		t.Fatalf("invalid isbn should render an error row: %s", rec.Body.String())
	}
}

// Scans help each other: a book saved by hand without a cover gets the
// cover when someone else scans it, and so does the owner's own re-scan.
func TestScanEnrichesSharedBook(t *testing.T) {
	h := newStack(t)
	ctx := context.Background()
	const isbn = "9788202000002"

	// u2 typed it in by hand earlier (no cover).
	if _, err := h.shelf.Add(ctx, "u2", shelf.AddRequest{Book: book.Book{ISBN: isbn, Title: "markens grode", Author: "hamsun"}}); err != nil {
		t.Fatal(err)
	}

	// u1 scans it: the preview shows the cover, and u2's copy gets it too.
	rec := call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {isbn}}, "")
	if !strings.Contains(rec.Body.String(), "https://c/mg.jpg") {
		t.Fatalf("preview should show the found cover: %s", rec.Body.String())
	}
	it, err := h.shelf.GetByISBN(ctx, "u2", isbn)
	if err != nil || it.Book.CoverURL != "https://c/mg.jpg" || it.Book.Source != "nb" || it.Book.Title != "Markens grøde" {
		t.Fatalf("u2's book after u1's scan = %+v, %v", it, err)
	}
}

func TestRescanOfOwnedBookFillsCover(t *testing.T) {
	h := newStack(t)
	ctx := context.Background()
	const isbn = "9788202000002"

	if _, err := h.shelf.Add(ctx, "u1", shelf.AddRequest{Book: book.Book{ISBN: isbn, Title: "Markens grøde", Author: "Knut Hamsun", Source: "nb"}}); err != nil {
		t.Fatal(err)
	}
	rec := call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {isbn}}, "")
	if !strings.Contains(rec.Body.String(), `data-state="owned"`) {
		t.Fatalf("re-scan should say the book is already owned: %s", rec.Body.String())
	}
	if it, err := h.shelf.GetByISBN(ctx, "u1", isbn); err != nil || it.Book.CoverURL != "https://c/mg.jpg" {
		t.Fatalf("owned book after re-scan = %+v, %v", it, err)
	}
}

// The library's reading-status filter must narrow the result set, and the
// cards must say which books are being read or have been read.
func TestLibraryStatusFilterAndBadges(t *testing.T) {
	h := newStack(t)

	for _, isbn := range []string{"9788202000001", "9788202000002"} {
		if rec := call(h.scanSubmit, "POST", "/books/scan", url.Values{"isbn": {isbn}, "auto": {"true"}}, ""); rec.Code != http.StatusOK {
			t.Fatalf("scan %s: %d", isbn, rec.Code)
		}
	}

	// No badge while both are unread: that is the default status.
	rec := call(h.librarySearch, "GET", "/books/search", nil, "")
	if strings.Contains(rec.Body.String(), "book-card__status") {
		t.Errorf("unread books should carry no status badge: %s", rec.Body.String())
	}

	// Mark Sult as read, via its library entry.
	it, err := h.shelf.GetByISBN(context.Background(), "u1", "9788202000001")
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(h.bookUpdate, "PATCH", "/books/"+it.ID, url.Values{"status": {library.StatusRead}}, it.ID); rec.Code != http.StatusOK {
		t.Fatalf("update status: %d %s", rec.Code, rec.Body.String())
	}

	rec = call(h.librarySearch, "GET", "/books/search?status=read", nil, "")
	body := rec.Body.String()
	if !strings.Contains(body, "Sult") || strings.Contains(body, "Markens grøde") {
		t.Errorf("status=read should show only Sult: %s", body)
	}
	if !strings.Contains(body, "book-card__status--read") || !strings.Contains(body, "Lest") {
		t.Errorf("read book should carry a badge: %s", body)
	}
	// Total stays the whole library even though the list is filtered.
	if !strings.Contains(body, "Viser 1 av 2") {
		t.Errorf("filtered count should read 1 of 2: %s", body)
	}

	rec = call(h.librarySearch, "GET", "/books/search?status=reading", nil, "")
	if !strings.Contains(rec.Body.String(), "Ingen bøker har denne lesestatusen") {
		t.Errorf("empty status filter needs its own message: %s", rec.Body.String())
	}

	// The filter survives into the paging URL, so infinite scroll keeps it.
	q := parseLibraryQuery(httptest.NewRequest("GET", "/books/search?status=read&q=sult", nil))
	if got := q.pageURL(2); !strings.Contains(got, "status=read") {
		t.Errorf("pageURL = %q, want it to keep status=read", got)
	}
}

// An address that matches no route must say so, with a 404 — not answer
// 200 with the front page, which a bare "GET /" pattern would have done.
func TestUnknownPathIs404(t *testing.T) {
	h := newStack(t)
	// A nil verifier/auth client is enough here: auth.Optional only reaches
	// them when the request carries session cookies, and none of these do.
	srv := New(":0", h.render, h.shelf, h.lookup, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	for _, tt := range []struct {
		method, path string
		wantStatus   int
		wantBody     string
	}{
		{"GET", "/", http.StatusOK, "hyllis"},
		{"GET", "/hyler", http.StatusNotFound, "står ikke i noen hylle"},
		{"GET", "/library/nope", http.StatusNotFound, "står ikke i noen hylle"},
		{"POST", "/noe-helt-annet", http.StatusNotFound, "står ikke i noen hylle"},
	} {
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
		if rec.Code != tt.wantStatus {
			t.Errorf("%s %s = %d, want %d", tt.method, tt.path, rec.Code, tt.wantStatus)
		}
		if !strings.Contains(rec.Body.String(), tt.wantBody) {
			t.Errorf("%s %s body missing %q", tt.method, tt.path, tt.wantBody)
		}
	}
}

// fakeCovers stands in for internal/cover in the API: it answers for one
// URL and nothing else, so the relay can be exercised without reaching a
// real provider.
type fakeCovers struct{ calls int }

func (f *fakeCovers) Fetch(_ context.Context, rawURL string) (*api.Image, error) {
	f.calls++
	switch rawURL {
	case "https://provider.example/good.png":
		return &api.Image{ContentType: "image/png", Data: []byte("\x89PNG-data")}, nil
	case "https://provider.example/gone.png":
		return nil, cover.ErrNotFound
	default:
		return nil, cover.ErrInvalidURL
	}
}

// A cover must reach the browser from hyllis' own origin, relayed through
// the lookup API — the browser must never connect to the bookshop.
func TestCoverRelay(t *testing.T) {
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	covers := &fakeCovers{}
	apiSrv := httptest.NewServer(apiserver.Handler(apiserver.Deps{
		Lookup: stubResolver{},
		Covers: covers,
		Log:    discard,
	}))
	defer apiSrv.Close()

	render, err := web.New()
	if err != nil {
		t.Fatal(err)
	}
	shelfSvc := shelf.NewService(book.NewMemoryRepository(nil), library.NewMemoryRepository(), library.NewMemoryShelfRepository(), user.NewMemoryRepository(), discard)
	h := newHandlers(render, shelfSvc, api.NewClient(apiSrv.URL), nil, nil, discard)

	rec := call(h.cover, "GET", "/covers?url=https%3A%2F%2Fprovider.example%2Fgood.png", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("relay: %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("content type = %q, want image/png", got)
	}
	if rec.Body.String() != "\x89PNG-data" {
		t.Errorf("relayed body = %q", rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age=") {
		t.Errorf("a relayed cover should be cacheable, got %q", cc)
	}

	// Anything that fails answers with the placeholder, never an error:
	// a broken-image icon in the middle of a bookshelf is worse than a
	// blank panel.
	for _, target := range []string{
		"/covers?url=https%3A%2F%2Fprovider.example%2Fgone.png",
		"/covers?url=https%3A%2F%2Fprovider.example%2Frefused.png",
		"/covers",
	} {
		rec := call(h.cover, "GET", target, nil, "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d, want 200 with the placeholder", target, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "image/svg+xml" {
			t.Errorf("%s content type = %q, want the placeholder", target, got)
		}
	}

	// A missing URL must not cost a call to the API at all.
	if covers.calls != 3 {
		t.Errorf("API fetches = %d, want 3 (the empty url is answered locally)", covers.calls)
	}
}

// TestBoostedNavigationLeavesTheScanPageAlone covers the two deliberate
// holes in hx-boost (see layout.html). The scanner starts its camera when
// the page loads and stops it on pagehide, and a boosted navigation fires
// neither — so the scan page must be entered and left with a real page
// load, while the rest of the site swaps the body.
func TestBoostedNavigationLeavesTheScanPageAlone(t *testing.T) {
	h := newStack(t)

	library := call(h.libraryPage, "GET", "/library", nil, "").Body.String()
	if !strings.Contains(library, `<div class="site-header__bar" hx-boost="true">`) {
		t.Error("the library page's header should boost its navigation")
	}
	if !strings.Contains(library, `<a href="/scan" hx-boost="false"`) {
		t.Error("the link to the scan page must opt out of boosting")
	}

	scan := call(h.scanPage, "GET", "/scan", nil, "").Body.String()
	if strings.Contains(scan, `hx-boost="true"`) {
		t.Error("nothing on the scan page may be boosted: leaving it has to stop the camera")
	}
}

// TestHomeGreetsByNameFromTheToken pins the front page's name to the
// verified access token's user_metadata, so rendering it costs no extra
// database read.
func TestHomeGreetsByNameFromTheToken(t *testing.T) {
	h := newStack(t)

	r := httptest.NewRequest("GET", "/", nil)
	claims := auth.Claims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: "u1"},
		Email:            "u1@example.com",
		UserMetadata:     map[string]any{"name": " Lars "},
	}
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	rec := httptest.NewRecorder()
	h.home(rec, r)

	if !strings.Contains(rec.Body.String(), "Hei, Lars!") {
		t.Error("the home page should greet the name carried in the token")
	}

	// No name in the token (the user never chose one) is not an email
	// address to greet them by.
	plain := call(h.home, "GET", "/", nil, "").Body.String()
	if strings.Contains(plain, "u1@example.com") {
		t.Error("the home page must not greet someone by their email address")
	}
}
