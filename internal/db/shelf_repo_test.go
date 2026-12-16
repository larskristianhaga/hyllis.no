package db

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

func TestShelfRepository_CreateGetListUpdateDelete(t *testing.T) {
	tx := withTx(t)
	users := NewUserRepository(tx)
	shelves := NewShelfRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "hylle@example.no", DisplayName: "Hylle"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}

	first := &library.Shelf{UserID: u.ID, Name: "Stua, hylle 1", Position: 0}
	if err := shelves.Create(ctx, first); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("Create did not populate id/created_at: %+v", first)
	}

	second := &library.Shelf{UserID: u.ID, Name: "Stua, hylle 2", Position: 1}
	if err := shelves.Create(ctx, second); err != nil {
		t.Fatalf("Create second: %v", err)
	}

	got, err := shelves.GetByID(ctx, first.ID)
	if err != nil || got.Name != first.Name {
		t.Fatalf("GetByID = %+v, %v", got, err)
	}

	list, err := shelves.ListByUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListByUser: %v", err)
	}
	if len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("ListByUser = %+v, want the two shelves in position order", list)
	}

	first.Name = "Stua, krimhylla"
	if err := shelves.Update(ctx, first); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got, _ := shelves.GetByID(ctx, first.ID); got.Name != "Stua, krimhylla" {
		t.Errorf("name after Update = %q", got.Name)
	}
	if err := shelves.Delete(ctx, first.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := shelves.GetByID(ctx, first.ID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("GetByID after Delete = %v, want ErrNotFound", err)
	}
	if err := shelves.Delete(ctx, first.ID); !errors.Is(err, library.ErrNotFound) {
		t.Errorf("Delete twice = %v, want ErrNotFound", err)
	}
}

// A unique violation aborts the surrounding transaction, so the duplicate
// cases get a transaction of their own (as for books and library entries).
func TestShelfRepository_DuplicateNameIsRejected(t *testing.T) {
	tx := withTx(t)
	users := NewUserRepository(tx)
	shelves := NewShelfRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "dup@example.no", DisplayName: "Dup"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	other := &user.User{Email: "annen@example.no", DisplayName: "Annen"}
	if err := users.Create(ctx, other); err != nil {
		t.Fatalf("create other user: %v", err)
	}

	if err := shelves.Create(ctx, &library.Shelf{UserID: u.ID, Name: "Krim"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Two users may both have a shelf called "Krim"; one user may not.
	if err := shelves.Create(ctx, &library.Shelf{UserID: other.ID, Name: "Krim"}); err != nil {
		t.Fatalf("Create same name for another user: %v", err)
	}
	if err := shelves.Create(ctx, &library.Shelf{UserID: u.ID, Name: "Krim"}); !errors.Is(err, library.ErrDuplicateShelf) {
		t.Fatalf("Create duplicate name = %v, want library.ErrDuplicateShelf", err)
	}
}

func TestShelfRepository_RenameOntoExistingNameIsRejected(t *testing.T) {
	tx := withTx(t)
	users := NewUserRepository(tx)
	shelves := NewShelfRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "rename@example.no", DisplayName: "Rename"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	first := &library.Shelf{UserID: u.ID, Name: "Krim"}
	if err := shelves.Create(ctx, first); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := shelves.Create(ctx, &library.Shelf{UserID: u.ID, Name: "Sakprosa", Position: 1}); err != nil {
		t.Fatalf("Create second: %v", err)
	}

	first.Name = "Sakprosa"
	if err := shelves.Update(ctx, first); !errors.Is(err, library.ErrDuplicateShelf) {
		t.Fatalf("Update onto an existing name = %v, want library.ErrDuplicateShelf", err)
	}
}

// Place is the only write path for shelf placement, so it carries the
// ordering invariant: entry i lands at sort_index i, and ids belonging to
// another user are left alone.
func TestLibraryRepository_Place(t *testing.T) {
	tx := withTx(t)
	books := NewBookRepository(tx)
	users := NewUserRepository(tx)
	entries := NewLibraryRepository(tx)
	shelves := NewShelfRepository(tx)
	ctx := context.Background()

	owner := &user.User{Email: "eier@example.no", DisplayName: "Eier"}
	other := &user.User{Email: "andre@example.no", DisplayName: "Andre"}
	for _, u := range []*user.User{owner, other} {
		if err := users.Create(ctx, u); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}

	sh := &library.Shelf{UserID: owner.ID, Name: "Krim"}
	if err := shelves.Create(ctx, sh); err != nil {
		t.Fatalf("create shelf: %v", err)
	}

	ids := make([]string, 0, 3)
	for i := range 3 {
		b := &book.Book{ISBN: fmt.Sprintf("978000000003%d", i), Title: fmt.Sprintf("Bok %d", i), Author: "A", Source: "manual"}
		if err := books.Create(ctx, b); err != nil {
			t.Fatalf("create book: %v", err)
		}
		e := &library.Entry{UserID: owner.ID, BookID: b.ID}
		if err := entries.Create(ctx, e); err != nil {
			t.Fatalf("create entry: %v", err)
		}
		if e.ShelfID != "" {
			t.Fatalf("a new entry should start unplaced, got shelf %q", e.ShelfID)
		}
		ids = append(ids, e.ID)
	}

	// Place them in reverse order and read the indexes back.
	reversed := []string{ids[2], ids[1], ids[0]}
	if err := entries.Place(ctx, owner.ID, sh.ID, reversed); err != nil {
		t.Fatalf("Place: %v", err)
	}
	for want, id := range reversed {
		got, err := entries.GetByID(ctx, id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if got.ShelfID != sh.ID || got.SortIndex != want {
			t.Errorf("entry %s = shelf %q index %d, want shelf %q index %d", id, got.ShelfID, got.SortIndex, sh.ID, want)
		}
	}

	// An empty shelf id takes a book off the shelf.
	if err := entries.Place(ctx, owner.ID, "", []string{ids[0]}); err != nil {
		t.Fatalf("Place with empty shelf: %v", err)
	}
	if got, _ := entries.GetByID(ctx, ids[0]); got.ShelfID != "" {
		t.Errorf("shelf id after unplacing = %q, want empty", got.ShelfID)
	}

	// Another user's id must not move, even though it's in the list.
	foreignBook := &book.Book{ISBN: "9780000000040", Title: "Deres", Author: "A", Source: "manual"}
	if err := books.Create(ctx, foreignBook); err != nil {
		t.Fatalf("create book: %v", err)
	}
	foreign := &library.Entry{UserID: other.ID, BookID: foreignBook.ID}
	if err := entries.Create(ctx, foreign); err != nil {
		t.Fatalf("create foreign entry: %v", err)
	}
	if err := entries.Place(ctx, owner.ID, sh.ID, []string{foreign.ID}); err != nil {
		t.Fatalf("Place foreign id: %v", err)
	}
	if got, _ := entries.GetByID(ctx, foreign.ID); got.ShelfID != "" {
		t.Errorf("another user's entry was moved onto shelf %q", got.ShelfID)
	}

	// Update must not clobber placement (it only writes the edit fields).
	placed, _ := entries.GetByID(ctx, ids[1])
	placed.Notes = "Lånt bort"
	if err := entries.Update(ctx, placed); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got, _ := entries.GetByID(ctx, ids[1]); got.ShelfID != sh.ID || got.SortIndex != 1 {
		t.Errorf("placement after Update = shelf %q index %d, want shelf %q index 1", got.ShelfID, got.SortIndex, sh.ID)
	}

	// Deleting the shelf leaves the books in the library, unplaced.
	if err := shelves.Delete(ctx, sh.ID); err != nil {
		t.Fatalf("Delete shelf: %v", err)
	}
	for _, id := range ids {
		got, err := entries.GetByID(ctx, id)
		if err != nil {
			t.Fatalf("entry %s gone after deleting its shelf: %v", id, err)
		}
		if got.ShelfID != "" {
			t.Errorf("entry %s still points at the deleted shelf", id)
		}
	}
}
