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
