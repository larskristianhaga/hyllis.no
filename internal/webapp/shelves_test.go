package webapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"

	"net/http/httptest"
)

// callWith is call() for routes with more than one path parameter.
func callWith(h http.HandlerFunc, method, target string, form url.Values, path map[string]string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, body)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	for k, v := range path {
		r.SetPathValue(k, v)
	}
	claims, _ := stubVerifier{}.Verify("tok")
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

// addOwnedBook puts a book straight into the test user's library and
// returns its library entry id.
func addOwnedBook(t *testing.T, h *handlers, isbn, title string, pages int) string {
	t.Helper()
	res, err := h.shelf.Add(context.Background(), "u1", shelf.AddRequest{Book: book.Book{
		ISBN: isbn, Title: title, Author: "Knut Hamsun", Pages: pages, Source: "nb",
	}})
	if err != nil {
		t.Fatalf("Add %q: %v", title, err)
	}
	return res.Item.ID
}

// shelfIDFrom digs the created shelf's id out of the rendered board, which
// is the only place the handlers expose it.
func shelfIDFrom(t *testing.T, html string) string {
	t.Helper()
	m := regexp.MustCompile(`hx-patch="/shelves/([^"]+)"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no shelf id in rendered board:\n%s", html)
	}
	return m[1]
}

func TestShelvesPageFlow(t *testing.T) {
	h := newStack(t)

	// An empty board still renders, and says so.
	rec := call(h.shelvesPage, "GET", "/shelves", nil, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ingen hyller ennå") {
		t.Fatalf("empty shelves page: %d %s", rec.Code, rec.Body.String())
	}

	sult := addOwnedBook(t, h, "9788202000001", "Sult", 240)
	grode := addOwnedBook(t, h, "9788202000002", "Markens grøde", 600)

	// Both books start out unplaced.
	rec = call(h.shelvesPage, "GET", "/shelves", nil, "")
	if !strings.Contains(rec.Body.String(), "Ikke satt i hylle (2)") {
		t.Fatalf("want 2 unplaced books:\n%s", rec.Body.String())
	}

	// Create a shelf.
	rec = call(h.shelfCreate, "POST", "/shelves", url.Values{"name": {"Stua, hylle 2"}}, "")
	html := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(html, "Stua, hylle 2") {
		t.Fatalf("create shelf: %d %s", rec.Code, html)
	}
	shelfID := shelfIDFrom(t, html)

	// A duplicate name is reported, not created twice.
	rec = call(h.shelfCreate, "POST", "/shelves", url.Values{"name": {"Stua, hylle 2"}}, "")
	if !strings.Contains(rec.Body.String(), "allerede en hylle med det navnet") {
		t.Errorf("duplicate shelf name should be reported:\n%s", rec.Body.String())
	}

	// Place both books, thin one first.
	for _, id := range []string{sult, grode} {
		rec = callWith(h.shelfPlace, "POST", "/shelves/x/books", url.Values{"entry_id": {id}}, map[string]string{"id": shelfID})
		if rec.Code != http.StatusOK {
			t.Fatalf("place %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	html = rec.Body.String()

	// The drawing is there, with one spine rect per book and the real
	// thicknesses: 240 pages is narrower than 600.
	if !strings.Contains(html, "<svg") || strings.Count(html, `class="spine__board"`) != 2 {
		t.Fatalf("want two drawn spines:\n%s", html)
	}
	widths := regexp.MustCompile(`class="spine__board" x="(\d+)" y="\d+" width="(\d+)"`).FindAllStringSubmatch(html, -1)
	if len(widths) != 2 {
		t.Fatalf("could not read spine geometry from:\n%s", html)
	}
	if widths[0][2] >= widths[1][2] {
		t.Errorf("240-page book should draw narrower than the 600-page one, got widths %s and %s", widths[0][2], widths[1][2])
	}
	// The second spine starts exactly where the first one ends — books
	// stand side by side, with no gaps.
	if want := fmt.Sprintf("%d", shelfPadMM+(book.Book{Pages: 240}).SpineMM()); widths[1][1] != want {
		t.Errorf("second spine starts at x=%s, want %s", widths[1][1], want)
	}
	if !strings.Contains(html, "Ikke satt i hylle</h2>") {
		t.Errorf("nothing should be left unplaced:\n%s", html)
	}

	// Move the right-hand book left; the drawing order follows.
	rec = callWith(h.shelfMove, "POST", "/shelves/x/books/y/move", url.Values{"dir": {"left"}},
		map[string]string{"id": shelfID, "entryId": grode})
	html = rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("move: %d %s", rec.Code, html)
	}
	if strings.Index(html, "Markens grøde") > strings.Index(html, ">Sult<") {
		t.Errorf("Markens grøde should now come first:\n%s", html)
	}

	// Take one book off the shelf: it goes back to unplaced, not away.
	rec = callWith(h.shelfRemove, "DELETE", "/shelves/x/books/y", nil,
		map[string]string{"id": shelfID, "entryId": sult})
	html = rec.Body.String()
	if !strings.Contains(html, "Ikke satt i hylle (1)") || strings.Count(html, `class="spine__board"`) != 1 {
		t.Fatalf("after removing one book:\n%s", html)
	}

	// Deleting the shelf keeps both books in the library.
	rec = call(h.shelfDelete, "DELETE", "/shelves/x", nil, shelfID)
	html = rec.Body.String()
	if !strings.Contains(html, "ingen hyller ennå") || !strings.Contains(html, "Ikke satt i hylle (2)") {
		t.Fatalf("after deleting the shelf:\n%s", html)
	}
	page, err := h.shelf.List(context.Background(), "u1", shelf.ListOptions{})
	if err != nil || page.Total != 2 {
		t.Errorf("library after shelf delete = %d books (%v), want 2", page.Total, err)
	}
}

// Another user's shelf must answer 404, not act.
func TestShelvesRejectForeignShelf(t *testing.T) {
	h := newStack(t)
	other, err := h.shelf.CreateShelf(context.Background(), "someone-else", "Deres hylle")
	if err != nil {
		t.Fatal(err)
	}
	mine := addOwnedBook(t, h, "9788202000001", "Sult", 240)

	if rec := call(h.shelfDelete, "DELETE", "/shelves/x", nil, other.ID); rec.Code != http.StatusNotFound {
		t.Errorf("delete foreign shelf = %d, want 404", rec.Code)
	}
	if rec := call(h.shelfRename, "PATCH", "/shelves/x", url.Values{"name": {"Min nå"}}, other.ID); rec.Code != http.StatusNotFound {
		t.Errorf("rename foreign shelf = %d, want 404", rec.Code)
	}
	rec := callWith(h.shelfPlace, "POST", "/shelves/x/books", url.Values{"entry_id": {mine}}, map[string]string{"id": other.ID})
	if rec.Code != http.StatusNotFound {
		t.Errorf("place on foreign shelf = %d, want 404", rec.Code)
	}
}

// Confirming a scanned book must keep what the lookup found — the binding
// above all, since it is what makes the drawn shelf vary in height.
func TestConfirmKeepsShelfFields(t *testing.T) {
	h := newStack(t)

	rec := call(h.confirmSubmit, "POST", "/books/confirm", url.Values{
		"isbn": {"9788202000001"}, "title": {"Rødstrupe"}, "author": {"Jo Nesbø"},
		"source": {"ark"}, "pages": {"528"},
		"format":         {book.FormatPocket},
		"back_cover_url": {"https://example.com/backcover.jpg"},
		"categories":     {"Skjønnlitteratur", "Krimbøker og spenning"},
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}

	page, err := h.shelf.List(context.Background(), "u1", shelf.ListOptions{})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("List = %+v, %v", page, err)
	}
	got := page.Items[0].Book
	if got.Format != book.FormatPocket {
		t.Errorf("Format = %q, want %q", got.Format, book.FormatPocket)
	}
	if got.BackCoverURL != "https://example.com/backcover.jpg" {
		t.Errorf("BackCoverURL = %q", got.BackCoverURL)
	}
	if len(got.Categories) != 2 || got.Categories[0] != "Skjønnlitteratur" {
		t.Errorf("Categories = %v", got.Categories)
	}
	// And a pocket now stands lower than the default on the drawing.
	if got.HeightMM() >= book.DefaultHeightMM {
		t.Errorf("a pocket drew %d mm tall, want less than %d", got.HeightMM(), book.DefaultHeightMM)
	}
}

// Every shelf on the page is drawn at one vertical scale, and nothing is
// drawn above the top of the frame — a book taller than the default used
// to be given a negative y, which clipped its title.
func TestShelvesShareOneDrawingHeight(t *testing.T) {
	h := newStack(t)
	ctx := context.Background()

	pockets, err := h.shelf.CreateShelf(ctx, "u1", "Bare pocket")
	if err != nil {
		t.Fatal(err)
	}
	mixed, err := h.shelf.CreateShelf(ctx, "u1", "Med innbundet")
	if err != nil {
		t.Fatal(err)
	}
	place := func(shelfID, isbn, title, format string) {
		t.Helper()
		res, err := h.shelf.Add(ctx, "u1", shelf.AddRequest{Book: book.Book{
			ISBN: isbn, Title: title, Author: "A", Pages: 300, Format: format, Source: "ark",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.shelf.Place(ctx, "u1", shelfID, res.Item.ID); err != nil {
			t.Fatal(err)
		}
	}
	place(pockets.ID, "9788202000010", "En pocket", book.FormatPocket)
	place(mixed.ID, "9788202000011", "En innbundet", book.FormatInnbundet)

	html := call(h.shelvesPage, "GET", "/shelves", nil, "").Body.String()

	boxes := regexp.MustCompile(`viewBox="0 0 \d+ (\d+)"`).FindAllStringSubmatch(html, -1)
	if len(boxes) != 2 {
		t.Fatalf("found %d drawings, want 2", len(boxes))
	}
	if boxes[0][1] != boxes[1][1] {
		t.Errorf("drawings have heights %s and %s; both shelves must share one scale", boxes[0][1], boxes[1][1])
	}
	tall := (book.Book{Format: book.FormatInnbundet}).HeightMM()
	if boxes[0][1] != fmt.Sprintf("%d", tall+shelfFloorMM) {
		t.Errorf("drawing height = %s, want %d (the tallest book plus the shelf board)", boxes[0][1], tall+shelfFloorMM)
	}

	// No spine starts above the frame.
	for _, m := range regexp.MustCompile(`class="spine__board" x="\d+" y="(-?\d+)"`).FindAllStringSubmatch(html, -1) {
		if strings.HasPrefix(m[1], "-") {
			t.Errorf("a spine was drawn at y=%s, above the top of the frame", m[1])
		}
	}
	// And the pocket really is drawn lower than the hardback.
	heights := regexp.MustCompile(`class="spine__board" x="\d+" y="\d+" width="\d+" height="(\d+)"`).FindAllStringSubmatch(html, -1)
	if len(heights) != 2 || heights[0][1] == heights[1][1] {
		t.Errorf("spine heights = %v, want two different ones", heights)
	}
}
