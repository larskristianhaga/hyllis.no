package shelf_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

const known = "9788202000001"

func newService() *shelf.Service {
	return shelf.NewService(
		book.NewMemoryRepository(nil),
		library.NewMemoryRepository(),
		library.NewMemoryShelfRepository(),
		user.NewMemoryRepository(),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
}

func TestLibraryLifecycleAndOwnership(t *testing.T) {
	s := newService()
	ctx := context.Background()
	alice, bob := "alice", "bob"
	sult := book.Book{ISBN: known, Title: "Sult", Author: "Knut Hamsun", Source: "nb"}

	res, err := s.Add(ctx, alice, shelf.AddRequest{Book: sult})
	if err != nil || res.Existed || res.Item.ID == "" || res.Item.Status != library.StatusUnread {
		t.Fatalf("first Add = %+v, %v", res, err)
	}
	id := res.Item.ID

	// Double-scan returns the existing entry instead of a duplicate.
	again, err := s.Add(ctx, alice, shelf.AddRequest{Book: sult})
	if err != nil || !again.Existed || again.Item.ID != id {
		t.Fatalf("second Add = %+v, %v", again, err)
	}

	// Another user shares the book row but gets their own entry.
	bobs, err := s.Add(ctx, bob, shelf.AddRequest{Book: sult})
	if err != nil || bobs.Existed || bobs.Item.ID == id {
		t.Fatalf("bob's Add = %+v, %v", bobs, err)
	}

	// Bob cannot see, edit or delete Alice's entry.
	if _, err := s.Get(ctx, bob, id); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob Get(alice's) err = %v, want ErrNotFound", err)
	}
	if _, err := s.Update(ctx, bob, id, shelf.EntryUpdate{Status: library.StatusRead}); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob Update(alice's) err = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, bob, id); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob Delete(alice's) err = %v, want ErrNotFound", err)
	}

	owned, err := s.GetByISBN(ctx, alice, known)
	if err != nil || owned.ID != id {
		t.Errorf("GetByISBN = %+v, %v", owned, err)
	}

	upd, err := s.Update(ctx, alice, id, shelf.EntryUpdate{Status: library.StatusReading, Notes: " god "})
	if err != nil || upd.Status != library.StatusReading || upd.Notes != "god" {
		t.Errorf("Update = %+v, %v", upd, err)
	}
	if _, err := s.Update(ctx, alice, id, shelf.EntryUpdate{Status: "bogus"}); !errors.Is(err, shelf.ErrInvalidStatus) {
		t.Errorf("Update(bogus status) err = %v", err)
	}
	if _, err := s.Update(ctx, alice, id, shelf.EntryUpdate{Status: library.StatusRead, Notes: strings.Repeat("x", shelf.MaxNotesLen+1)}); !errors.Is(err, shelf.ErrNotesTooLong) {
		t.Errorf("Update(long notes) err = %v", err)
	}

	if err := s.Delete(ctx, alice, id); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(ctx, alice, id); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("Get after delete err = %v", err)
	}
	if _, err := s.Get(ctx, bob, bobs.Item.ID); err != nil {
		t.Errorf("bob's entry should survive alice's delete: %v", err)
	}
}

func TestAddValidation(t *testing.T) {
	s := newService()
	ctx := context.Background()
	cases := []struct {
		req  shelf.AddRequest
		want error
	}{
		{shelf.AddRequest{Book: book.Book{ISBN: "12", Title: "T", Author: "A"}}, shelf.ErrInvalidISBN},
		{shelf.AddRequest{Book: book.Book{ISBN: known, Title: "", Author: "A"}}, shelf.ErrInvalidBook},
		{shelf.AddRequest{Book: book.Book{ISBN: known, Title: "T", Author: "A", Source: "evil"}}, shelf.ErrInvalidBook},
	}
	for _, c := range cases {
		if _, err := s.Add(ctx, "alice", c.req); !errors.Is(err, c.want) {
			t.Errorf("Add(%+v) err = %v, want %v", c.req.Book, err, c.want)
		}
	}
}

func TestListSearchSortAndPaging(t *testing.T) {
	s := newService()
	ctx := context.Background()
	u := "alice"

	titles := []string{"Bøker", "Anna", "Cirkus", "Dans", "Elv"}
	for i, title := range titles {
		isbn := "978000000000" + string(rune('0'+i))
		if _, err := s.Add(ctx, u, shelf.AddRequest{Book: book.Book{ISBN: isbn, Title: title, Author: "Forfatter " + title}}); err != nil {
			t.Fatal(err)
		}
	}

	p, err := s.List(ctx, u, shelf.ListOptions{Sort: shelf.SortTitle, PerPage: 2})
	if err != nil || p.Total != 5 || p.Matches != 5 || len(p.Items) != 2 || p.NextPage != 2 || p.Items[0].Book.Title != "Anna" {
		t.Fatalf("page 1 = %+v, %v", p, err)
	}
	p, err = s.List(ctx, u, shelf.ListOptions{Sort: shelf.SortTitle, PerPage: 2, Page: 3})
	if err != nil || len(p.Items) != 1 || p.NextPage != 0 || p.Items[0].Book.Title != "Elv" {
		t.Fatalf("page 3 = %+v, %v", p, err)
	}

	// Fuzzy, typo-tolerant search; Total stays the unfiltered size.
	p, err = s.List(ctx, u, shelf.ListOptions{Q: "cirkuss"})
	if err != nil || p.Total != 5 || p.Matches != 1 || p.Items[0].Book.Title != "Cirkus" {
		t.Fatalf("search = %+v, %v", p, err)
	}

	p, err = s.List(ctx, u, shelf.ListOptions{PerPage: -1})
	if err != nil || len(p.Items) != 5 {
		t.Fatalf("all = %d items, %v", len(p.Items), err)
	}

	// Another user's library is empty.
	p, err = s.List(ctx, "bob", shelf.ListOptions{})
	if err != nil || p.Total != 0 || len(p.Items) != 0 {
		t.Fatalf("bob's list = %+v, %v", p, err)
	}
}

func TestListFiltersByReadingStatus(t *testing.T) {
	s := newService()
	ctx := context.Background()
	u := "alice"

	var ids []string
	for i, title := range []string{"Lest", "Leser", "Urørt"} {
		isbn := "978100000000" + string(rune('0'+i))
		res, err := s.Add(ctx, u, shelf.AddRequest{Book: book.Book{ISBN: isbn, Title: title, Author: "A"}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Item.ID)
	}
	if _, err := s.Update(ctx, u, ids[0], shelf.EntryUpdate{Status: library.StatusRead}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, u, ids[1], shelf.EntryUpdate{Status: library.StatusReading}); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		status string
		want   []string
	}{
		{shelf.StatusAny, []string{"Lest", "Leser", "Urørt"}},
		{library.StatusRead, []string{"Lest"}},
		{library.StatusReading, []string{"Leser"}},
		// A book added without a status counts as unread.
		{library.StatusUnread, []string{"Urørt"}},
		// An unknown status filters nothing, like StatusAny.
		{"finished", []string{"Lest", "Leser", "Urørt"}},
	} {
		p, err := s.List(ctx, u, shelf.ListOptions{Status: tt.status, Sort: shelf.SortTitle})
		if err != nil {
			t.Fatalf("status %q: %v", tt.status, err)
		}
		var got []string
		for _, it := range p.Items {
			got = append(got, it.Book.Title)
		}
		slices.Sort(got)
		want := slices.Clone(tt.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("status %q = %v, want %v", tt.status, got, want)
		}
		// Total is always the whole library, however the list is filtered.
		if p.Total != 3 || p.Matches != len(tt.want) {
			t.Errorf("status %q: total=%d matches=%d, want 3/%d", tt.status, p.Total, p.Matches, len(tt.want))
		}
	}
}

func TestImport(t *testing.T) {
	s := newService()
	ctx := context.Background()
	u := "alice"

	if _, err := s.Add(ctx, u, shelf.AddRequest{Book: book.Book{ISBN: known, Title: "Sult", Author: "Knut Hamsun"}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Import(ctx, u, []shelf.AddRequest{
		{Book: book.Book{ISBN: known, Title: "Sult", Author: "Knut Hamsun"}},
		{Book: book.Book{ISBN: "9788202000002", Title: "Ny", Author: "A"}, Status: library.StatusRead, Notes: "n"},
		{Book: book.Book{ISBN: "bad", Title: "Ny", Author: "A"}},
	})
	if err != nil || res.Added != 1 || res.Existing != 1 || res.Skipped != 1 {
		t.Fatalf("Import = %+v, %v", res, err)
	}
	it, err := s.GetByISBN(ctx, u, "9788202000002")
	if err != nil || it.Status != library.StatusRead || it.Notes != "n" {
		t.Errorf("imported entry = %+v, %v", it, err)
	}

	if _, err := s.Import(ctx, u, make([]shelf.AddRequest, shelf.MaxImportItems+1)); !errors.Is(err, shelf.ErrTooManyItems) {
		t.Errorf("oversized Import err = %v", err)
	}
}

func TestProfile(t *testing.T) {
	s := newService()
	ctx := context.Background()

	if _, err := s.Profile(ctx, "alice"); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("Profile before sync err = %v", err)
	}
	if err := s.SyncProfile(ctx, "alice", "alice@example.com", " "); err != nil {
		t.Fatal(err)
	}
	p, err := s.Profile(ctx, "alice")
	if err != nil || p.DisplayName != "alice@example.com" {
		t.Errorf("Profile (no name) = %+v, %v", p, err)
	}
	if err := s.SyncProfile(ctx, "alice", "alice@example.com", "Alice"); err != nil {
		t.Fatal(err)
	}
	p, err = s.Profile(ctx, "alice")
	if err != nil || p.ID != "alice" || p.Email != "alice@example.com" || p.DisplayName != "Alice" {
		t.Errorf("Profile = %+v, %v", p, err)
	}
}

// One user's scan finding a cover fills it in for every owner of the
// shared book; a hand-typed row is upgraded to the provider's data.
func TestEnrichHelpsOtherOwners(t *testing.T) {
	s := newService()
	ctx := context.Background()

	if _, err := s.Add(ctx, "alice", shelf.AddRequest{Book: book.Book{ISBN: known, Title: "sult", Author: "hamsun"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enrich(ctx, book.Book{ISBN: "9780000000000", Title: "X", Author: "Y", Source: "nb"}); !errors.Is(err, shelf.ErrNotFound) {
		t.Fatalf("Enrich of unknown ISBN = %v, want ErrNotFound", err)
	}

	got, err := s.Enrich(ctx, book.Book{ISBN: known, Title: "Sult", Author: "Knut Hamsun", CoverURL: "https://c/sult.jpg", Source: "nb"})
	if err != nil || got.CoverURL != "https://c/sult.jpg" || got.Source != "nb" || got.Title != "Sult" {
		t.Fatalf("Enrich = %+v, %v", got, err)
	}

	it, err := s.GetByISBN(ctx, "alice", known)
	if err != nil || it.Book.CoverURL != "https://c/sult.jpg" || it.Book.Source != "nb" {
		t.Fatalf("alice's book after enrich = %+v, %v", it, err)
	}

	// A typed-in book (CSV import, manual form) never rewrites the row.
	if _, err := s.Enrich(ctx, book.Book{ISBN: known, Title: "Hacked", CoverURL: "https://evil", Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if it, _ := s.GetByISBN(ctx, "alice", known); it.Book.Title != "Sult" || it.Book.CoverURL != "https://c/sult.jpg" {
		t.Fatalf("manual Enrich changed the row: %+v", it.Book)
	}
}

// Colours reach the save path through a hidden form field, so by the time
// they get here they are user input like anything else, however well-formed
// internal/palette left them.
func TestAddKeepsOnlyWellFormedColors(t *testing.T) {
	s := newService()
	ctx := context.Background()

	res, err := s.Add(ctx, "alice", shelf.AddRequest{Book: book.Book{
		ISBN: known, Title: "Rødstrupe", Author: "Jo Nesbø", Source: "ark",
		CoverColors: []string{
			" #8B2F2F ",           // trimmed and lower-cased
			"#8b2f2f",             // the same colour again
			"red",                 // not a colour we write
			"#fff",                // too short
			"javascript:alert(1)", // not going anywhere near a page
			"#f0ece4", "#1a1a1a", "#222222", "#333333", "#444444", "#555555",
		},
		BackCoverColors: []string{"nonsense"},
	}})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}

	got := res.Item.Book.CoverColors
	if len(got) > 5 {
		t.Errorf("CoverColors = %v, want at most 5", got)
	}
	for _, c := range got {
		if len(c) != 7 || c[0] != '#' {
			t.Errorf("CoverColors = %v, want only #rrggbb values", got)
		}
	}
	if len(got) == 0 || got[0] != "#8b2f2f" {
		t.Errorf("CoverColors = %v, want the trimmed, lower-cased colour first", got)
	}
	if len(got) > 1 && got[1] == "#8b2f2f" {
		t.Errorf("CoverColors = %v, want the duplicate dropped", got)
	}
	if res.Item.Book.BackCoverColors != nil {
		t.Errorf("BackCoverColors = %v, want nothing kept from junk", res.Item.Book.BackCoverColors)
	}
}
