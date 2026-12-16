package db

import (
	"context"
	"errors"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

func TestLibraryRepository_CreateGetUpdateDelete(t *testing.T) {
	tx := withTx(t)
	books := NewBookRepository(tx)
	users := NewUserRepository(tx)
	entries := NewLibraryRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "leser@example.no", DisplayName: "Leser"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	b := &book.Book{ISBN: "9780000000020", Title: "Kristin Lavransdatter", Author: "Sigrid Undset", Source: "manual"}
	if err := books.Create(ctx, b); err != nil {
		t.Fatalf("create book: %v", err)
	}

	e := &library.Entry{UserID: u.ID, BookID: b.ID, Notes: "Julegave"}
	if err := entries.Create(ctx, e); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if e.ID == "" {
		t.Fatal("Create did not populate ID")
	}
	if e.Status != library.StatusUnread {
		t.Fatalf("Create default status = %q, want %q", e.Status, library.StatusUnread)
	}

	got, err := entries.GetByUserAndBook(ctx, u.ID, b.ID)
	if err != nil {
		t.Fatalf("GetByUserAndBook: %v", err)
	}
	if got.ID != e.ID {
		t.Fatalf("GetByUserAndBook id = %q, want %q", got.ID, e.ID)
	}

	list, err := entries.ListByUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListByUser: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListByUser returned %d entries, want 1", len(list))
	}

	e.Notes = "Lest på hytta"
	e.Status = library.StatusRead
	if err := entries.Update(ctx, e); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err = entries.GetByID(ctx, e.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Notes != "Lest på hytta" {
		t.Fatalf("GetByID after update notes = %q, want %q", got.Notes, "Lest på hytta")
	}
	if got.Status != library.StatusRead {
		t.Fatalf("GetByID after update status = %q, want %q", got.Status, library.StatusRead)
	}

	if err := entries.Delete(ctx, e.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := entries.GetByID(ctx, e.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("GetByID after delete = %v, want library.ErrNotFound", err)
	}
}

func TestLibraryRepository_DuplicateUserBookIsRejected(t *testing.T) {
	tx := withTx(t)
	books := NewBookRepository(tx)
	users := NewUserRepository(tx)
	entries := NewLibraryRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "duplikat@example.no", DisplayName: "Duplikat"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	b := &book.Book{ISBN: "9780000000021", Title: "Duplikatboken", Author: "En Forfatter", Source: "manual"}
	if err := books.Create(ctx, b); err != nil {
		t.Fatalf("create book: %v", err)
	}

	first := &library.Entry{UserID: u.ID, BookID: b.ID}
	if err := entries.Create(ctx, first); err != nil {
		t.Fatalf("Create first entry: %v", err)
	}

	second := &library.Entry{UserID: u.ID, BookID: b.ID}
	if err := entries.Create(ctx, second); !errors.Is(err, library.ErrDuplicateEntry) {
		t.Fatalf("Create duplicate (user_id, book_id) = %v, want library.ErrDuplicateEntry", err)
	}
}

var _ library.Repository = (*LibraryRepository)(nil)

// The free-text placement was dropped from the app but its column was left
// in the database, so nothing a user typed is lost. entryModel leaves the
// column out, which only helps if an ordinary update doesn't blank it.
func TestLibraryRepository_UpdateLeavesTheOldLocationColumnAlone(t *testing.T) {
	tx := withTx(t)
	books := NewBookRepository(tx)
	users := NewUserRepository(tx)
	entries := NewLibraryRepository(tx)
	ctx := context.Background()

	u := &user.User{Email: "plassering@example.no", DisplayName: "Leser"}
	if err := users.Create(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	b := &book.Book{ISBN: "9780000000021", Title: "Gymnaslærer Pedersen", Author: "Dag Solstad", Source: "manual"}
	if err := books.Create(ctx, b); err != nil {
		t.Fatalf("create book: %v", err)
	}
	e := &library.Entry{UserID: u.ID, BookID: b.ID, Notes: "Kjøpt brukt"}
	if err := entries.Create(ctx, e); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Written the way a row saved before the removal looks.
	if _, err := tx.NewRaw("UPDATE library_entries SET location = ? WHERE id = ?", "Stua, hylle 2", e.ID).Exec(ctx); err != nil {
		t.Fatalf("seed location: %v", err)
	}

	e.Status = library.StatusRead
	e.Notes = "Lest ferdig"
	if err := entries.Update(ctx, e); err != nil {
		t.Fatalf("Update: %v", err)
	}

	var location string
	if err := tx.NewRaw("SELECT location FROM library_entries WHERE id = ?", e.ID).Scan(ctx, &location); err != nil {
		t.Fatalf("read location back: %v", err)
	}
	if location != "Stua, hylle 2" {
		t.Errorf("location = %q after an update, want it untouched", location)
	}
}
