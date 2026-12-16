package shelf_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
)

// addBooks puts n books in userID's library and returns their entry ids, in
// the order they were added.
func addBooks(t *testing.T, s *shelf.Service, userID string, n int) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, n)
	for i := range n {
		isbn := fmt.Sprintf("978820200%04d", i)
		res, err := s.Add(ctx, userID, shelf.AddRequest{Book: book.Book{
			ISBN: isbn, Title: fmt.Sprintf("Bok %d", i), Author: "Forfatter", Source: "nb",
		}})
		if err != nil {
			t.Fatalf("Add book %d: %v", i, err)
		}
		ids = append(ids, res.Item.ID)
	}
	return ids
}

// shelfOrder returns the entry ids on the named shelf, left to right.
func shelfOrder(t *testing.T, s *shelf.Service, userID, name string) []string {
	t.Helper()
	board, err := s.Shelves(context.Background(), userID)
	if err != nil {
		t.Fatalf("Shelves: %v", err)
	}
	for _, sh := range board.Shelves {
		if sh.Name != name {
			continue
		}
		ids := make([]string, 0, len(sh.Items))
		for _, it := range sh.Items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	t.Fatalf("no shelf named %q", name)
	return nil
}

func TestCreateShelfValidation(t *testing.T) {
	s := newService()
	ctx := context.Background()

	if _, err := s.CreateShelf(ctx, "alice", "   "); !errors.Is(err, shelf.ErrShelfNameRequired) {
		t.Errorf("blank name = %v, want ErrShelfNameRequired", err)
	}
	long := strings.Repeat("å", shelf.MaxShelfName+1)
	if _, err := s.CreateShelf(ctx, "alice", long); !errors.Is(err, shelf.ErrShelfNameTooLong) {
		t.Errorf("long name = %v, want ErrShelfNameTooLong", err)
	}

	sh, err := s.CreateShelf(ctx, "alice", "  Stua, hylle 2  ")
	if err != nil || sh.Name != "Stua, hylle 2" {
		t.Fatalf("CreateShelf = %+v, %v; want the name trimmed", sh, err)
	}
	if _, err := s.CreateShelf(ctx, "alice", "Stua, hylle 2"); !errors.Is(err, shelf.ErrDuplicateShelf) {
		t.Errorf("same name twice = %v, want ErrDuplicateShelf", err)
	}
	// Someone else's shelf may share the name.
	if _, err := s.CreateShelf(ctx, "bob", "Stua, hylle 2"); err != nil {
		t.Errorf("same name for another user = %v, want nil", err)
	}
}

func TestPlaceAppendsAndMovesBetweenShelves(t *testing.T) {
	s := newService()
	ctx := context.Background()
	ids := addBooks(t, s, "alice", 3)

	krim, _ := s.CreateShelf(ctx, "alice", "Krim")
	annet, _ := s.CreateShelf(ctx, "alice", "Annet")

	for _, id := range ids {
		if err := s.Place(ctx, "alice", krim.ID, id); err != nil {
			t.Fatalf("Place: %v", err)
		}
	}
	// Placed books stand in the order they were placed, not newest-first.
	if got := shelfOrder(t, s, "alice", "Krim"); !slicesEqual(got, ids) {
		t.Errorf("Krim order = %v, want %v", got, ids)
	}

	// Placing again on the same shelf moves the book to the far right
	// instead of duplicating it.
	if err := s.Place(ctx, "alice", krim.ID, ids[0]); err != nil {
		t.Fatalf("re-Place: %v", err)
	}
	if got, want := shelfOrder(t, s, "alice", "Krim"), []string{ids[1], ids[2], ids[0]}; !slicesEqual(got, want) {
		t.Errorf("after re-Place order = %v, want %v", got, want)
	}

	// Moving to another shelf takes it off the first one.
	if err := s.Place(ctx, "alice", annet.ID, ids[1]); err != nil {
		t.Fatalf("Place on other shelf: %v", err)
	}
	if got, want := shelfOrder(t, s, "alice", "Krim"), []string{ids[2], ids[0]}; !slicesEqual(got, want) {
		t.Errorf("Krim after move = %v, want %v", got, want)
	}
	if got, want := shelfOrder(t, s, "alice", "Annet"), []string{ids[1]}; !slicesEqual(got, want) {
		t.Errorf("Annet after move = %v, want %v", got, want)
	}

	// An empty shelf id takes the book off the shelf entirely.
	if err := s.Place(ctx, "alice", "", ids[1]); err != nil {
		t.Fatalf("unplace: %v", err)
	}
	board, _ := s.Shelves(ctx, "alice")
	if len(board.Unplaced) != 1 || board.Unplaced[0].ID != ids[1] {
		t.Errorf("Unplaced = %+v, want just %s", board.Unplaced, ids[1])
	}
}

func TestShift(t *testing.T) {
	s := newService()
	ctx := context.Background()
	ids := addBooks(t, s, "alice", 3)
	sh, _ := s.CreateShelf(ctx, "alice", "Krim")
	for _, id := range ids {
		s.Place(ctx, "alice", sh.ID, id)
	}

	if err := s.Shift(ctx, "alice", ids[2], -1); err != nil {
		t.Fatalf("Shift left: %v", err)
	}
	if got, want := shelfOrder(t, s, "alice", "Krim"), []string{ids[0], ids[2], ids[1]}; !slicesEqual(got, want) {
		t.Errorf("after shift left = %v, want %v", got, want)
	}

	// Shifting past either end is a no-op, not an error.
	if err := s.Shift(ctx, "alice", ids[0], -1); err != nil {
		t.Errorf("Shift past left end = %v, want nil", err)
	}
	if got, want := shelfOrder(t, s, "alice", "Krim"), []string{ids[0], ids[2], ids[1]}; !slicesEqual(got, want) {
		t.Errorf("order changed at the end = %v, want %v", got, want)
	}

	// A book that isn't on a shelf has nowhere to shift.
	loose := addBooks(t, s, "alice", 4)[3]
	if err := s.Shift(ctx, "alice", loose, 1); !errors.Is(err, shelf.ErrNotOnShelf) {
		t.Errorf("Shift unplaced book = %v, want ErrNotOnShelf", err)
	}
}

// Deleting a shelf must never delete books: they go back to unplaced.
func TestDeleteShelfKeepsBooks(t *testing.T) {
	s := newService()
	ctx := context.Background()
	ids := addBooks(t, s, "alice", 2)
	sh, _ := s.CreateShelf(ctx, "alice", "Krim")
	for _, id := range ids {
		s.Place(ctx, "alice", sh.ID, id)
	}

	if err := s.DeleteShelf(ctx, "alice", sh.ID); err != nil {
		t.Fatalf("DeleteShelf: %v", err)
	}
	board, err := s.Shelves(ctx, "alice")
	if err != nil {
		t.Fatalf("Shelves: %v", err)
	}
	if len(board.Shelves) != 0 {
		t.Errorf("Shelves = %+v, want none left", board.Shelves)
	}
	if len(board.Unplaced) != len(ids) {
		t.Errorf("Unplaced = %d books, want all %d back", len(board.Unplaced), len(ids))
	}
	// Still in the library proper, too.
	page, err := s.List(ctx, "alice", shelf.ListOptions{})
	if err != nil || page.Total != len(ids) {
		t.Errorf("List total = %d (%v), want %d", page.Total, err, len(ids))
	}
}

// Another user's shelf id must be indistinguishable from one that doesn't
// exist, and must not be writable.
func TestShelfOwnership(t *testing.T) {
	s := newService()
	ctx := context.Background()
	aliceShelf, _ := s.CreateShelf(ctx, "alice", "Krim")
	bobBook := addBooks(t, s, "bob", 1)[0]

	if _, err := s.RenameShelf(ctx, "bob", aliceShelf.ID, "Mitt nå"); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob renaming alice's shelf = %v, want ErrNotFound", err)
	}
	if err := s.DeleteShelf(ctx, "bob", aliceShelf.ID); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob deleting alice's shelf = %v, want ErrNotFound", err)
	}
	if err := s.Place(ctx, "bob", aliceShelf.ID, bobBook); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("bob placing on alice's shelf = %v, want ErrNotFound", err)
	}
	if _, err := s.RenameShelf(ctx, "bob", "no-such-shelf", "Hei"); !errors.Is(err, shelf.ErrNotFound) {
		t.Errorf("unknown shelf = %v, want ErrNotFound", err)
	}

	// And alice's shelf is untouched.
	board, _ := s.Shelves(ctx, "alice")
	if len(board.Shelves) != 1 || board.Shelves[0].Name != "Krim" {
		t.Errorf("alice's shelves = %+v, want one named Krim", board.Shelves)
	}
}

func TestRenameShelf(t *testing.T) {
	s := newService()
	ctx := context.Background()
	sh, _ := s.CreateShelf(ctx, "alice", "Krim")
	s.CreateShelf(ctx, "alice", "Sakprosa")

	if _, err := s.RenameShelf(ctx, "alice", sh.ID, "Sakprosa"); !errors.Is(err, shelf.ErrDuplicateShelf) {
		t.Errorf("rename onto an existing name = %v, want ErrDuplicateShelf", err)
	}
	got, err := s.RenameShelf(ctx, "alice", sh.ID, "Krim og spenning")
	if err != nil || got.Name != "Krim og spenning" {
		t.Fatalf("RenameShelf = %+v, %v", got, err)
	}
	if names := shelfNames(t, s, "alice"); !slicesEqual(names, []string{"Krim og spenning", "Sakprosa"}) {
		t.Errorf("shelf names = %v, want the renamed one first (created first)", names)
	}
}

func shelfNames(t *testing.T, s *shelf.Service, userID string) []string {
	t.Helper()
	board, err := s.Shelves(context.Background(), userID)
	if err != nil {
		t.Fatalf("Shelves: %v", err)
	}
	out := make([]string, 0, len(board.Shelves))
	for _, sh := range board.Shelves {
		out = append(out, sh.Name)
	}
	return out
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAddValidatesShelfFields(t *testing.T) {
	s := newService()
	ctx := context.Background()
	base := func() book.Book {
		return book.Book{ISBN: "9788202000099", Title: "Bok", Author: "A", Source: "ark"}
	}

	bad := base()
	bad.Format = "paperback"
	if _, err := s.Add(ctx, "alice", shelf.AddRequest{Book: bad}); !errors.Is(err, shelf.ErrInvalidBook) {
		t.Errorf("unknown format = %v, want ErrInvalidBook", err)
	}

	// Categories arrive from a form on the save path, so they're trimmed,
	// de-duplicated and bounded.
	messy := base()
	messy.Format = book.FormatInnbundet
	messy.Categories = []string{"  Krim  ", "Krim", "", strings.Repeat("x", shelf.MaxCategoryLen+50)}
	for i := range shelf.MaxCategories + 5 {
		messy.Categories = append(messy.Categories, fmt.Sprintf("Sjanger %d", i))
	}
	res, err := s.Add(ctx, "alice", shelf.AddRequest{Book: messy})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	got := res.Item.Book.Categories
	if len(got) != shelf.MaxCategories {
		t.Fatalf("stored %d categories, want the cap of %d", len(got), shelf.MaxCategories)
	}
	if got[0] != "Krim" {
		t.Errorf("first category = %q, want it trimmed to %q", got[0], "Krim")
	}
	if len(got) > 1 && got[1] == "Krim" {
		t.Error("duplicate category was stored")
	}
	for _, c := range got {
		if len([]rune(c)) > shelf.MaxCategoryLen {
			t.Errorf("category %q is longer than the cap", c)
		}
	}
	if res.Item.Book.Format != book.FormatInnbundet {
		t.Errorf("Format = %q, want it kept", res.Item.Book.Format)
	}
}
