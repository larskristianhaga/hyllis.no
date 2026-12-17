package shelf_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

// countingBooks wraps a book repository and counts how a caller reaches for
// books: one id at a time, or in batches.
type countingBooks struct {
	book.Repository
	singles int
	batches int
}

func (c *countingBooks) GetByID(ctx context.Context, id string) (*book.Book, error) {
	c.singles++
	return c.Repository.GetByID(ctx, id)
}

func (c *countingBooks) GetByIDs(ctx context.Context, ids []string) (map[string]*book.Book, error) {
	c.batches++
	return c.Repository.GetByIDs(ctx, ids)
}

// TestListingALibraryTakesOneBookQuery pins down the fix for an N+1: every
// page that lists books (the front page, the library, a search, the
// shelves) used to resolve one book per entry, which against Postgres is a
// network round trip per book. They must each cost a single batched read
// no matter how big the library is.
func TestListingALibraryTakesOneBookQuery(t *testing.T) {
	ctx := context.Background()
	books := &countingBooks{Repository: book.NewMemoryRepository(nil)}
	s := shelf.NewService(
		books,
		library.NewMemoryRepository(),
		library.NewMemoryShelfRepository(),
		user.NewMemoryRepository(),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	const owner = "alice"
	const size = 50
	for i := range size {
		b := book.Book{
			ISBN:   fmt.Sprintf("978820200%04d", i),
			Title:  fmt.Sprintf("Bok %d", i),
			Author: fmt.Sprintf("Forfatter %d", i%5),
			Source: "nb",
		}
		if _, err := s.Add(ctx, owner, shelf.AddRequest{Book: b}); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"List", func() error {
			_, err := s.List(ctx, owner, shelf.ListOptions{})
			return err
		}},
		{"List with a query", func() error {
			_, err := s.List(ctx, owner, shelf.ListOptions{Q: "bok"})
			return err
		}},
		{"Snapshot", func() error {
			_, err := s.Snapshot(ctx, owner, 4, time.Now())
			return err
		}},
		{"Shelves", func() error {
			_, err := s.Shelves(ctx, owner)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			books.singles, books.batches = 0, 0
			if err := tc.call(); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if books.batches != 1 {
				t.Errorf("%s made %d batched book reads, want exactly 1", tc.name, books.batches)
			}
			if books.singles != 0 {
				t.Errorf("%s resolved %d books one at a time, want 0 (that is the N+1 this guards)", tc.name, books.singles)
			}
		})
	}
}

// TestListingSurvivesAMissingBook keeps userRows' behaviour when an entry
// points at a book row that is gone: that entry is skipped, the rest of the
// library still renders.
func TestListingSurvivesAMissingBook(t *testing.T) {
	ctx := context.Background()
	lib := library.NewMemoryRepository()
	s := shelf.NewService(
		book.NewMemoryRepository(nil),
		lib,
		library.NewMemoryShelfRepository(),
		user.NewMemoryRepository(),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	const owner = "alice"
	if _, err := s.Add(ctx, owner, shelf.AddRequest{Book: book.Book{ISBN: known, Title: "Sult", Author: "Knut Hamsun", Source: "nb"}}); err != nil {
		t.Fatal(err)
	}
	if err := lib.Create(ctx, &library.Entry{UserID: owner, BookID: "9780000000000", Status: library.StatusUnread}); err != nil {
		t.Fatal(err)
	}

	page, err := s.List(ctx, owner, shelf.ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Book.Title != "Sult" {
		t.Errorf("List returned %d items, want only the one whose book exists", len(page.Items))
	}
}
