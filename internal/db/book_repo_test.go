package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/larskristianhaga/hyllis.no/internal/book"
)

func TestBookRepository_CreateGetListUpdateDelete(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b := &book.Book{
		ISBN:     "9780000000001",
		Title:    "Testing i praksis",
		Author:   "Ada Testesen",
		Year:     2024,
		Language: "no",
		Pages:    200,
		Source:   "manual",
	}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if b.ID == "" {
		t.Fatal("Create did not populate ID")
	}
	if b.CreatedAt.IsZero() {
		t.Fatal("Create did not populate CreatedAt")
	}

	got, err := repo.GetByID(ctx, b.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Title != b.Title || got.ISBN != b.ISBN {
		t.Fatalf("GetByID returned %+v, want title/isbn matching %+v", got, b)
	}

	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List returned %d books, want 1", len(list))
	}

	b.Title = "Testing i praksis, 2. utgave"
	if err := repo.Update(ctx, b); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err = repo.GetByID(ctx, b.ID)
	if err != nil {
		t.Fatalf("GetByID after update: %v", err)
	}
	if got.Title != b.Title {
		t.Fatalf("GetByID after update = %q, want %q", got.Title, b.Title)
	}

	if err := repo.Delete(ctx, b.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := repo.GetByID(ctx, b.ID); !errors.Is(err, book.ErrNotFound) {
		t.Fatalf("GetByID after delete = %v, want book.ErrNotFound", err)
	}
}

func TestBookRepository_GetByISBN(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b := &book.Book{ISBN: "9780000000002", Title: "Fjellet og fjorden", Author: "Ola Nordmann", Source: "manual"}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := repo.GetByISBN(ctx, b.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN: %v", err)
	}
	if got.ID != b.ID {
		t.Fatalf("GetByISBN returned id %q, want %q", got.ID, b.ID)
	}

	if _, err := repo.GetByISBN(ctx, "9999999999999"); !errors.Is(err, book.ErrNotFound) {
		t.Fatalf("GetByISBN for unknown isbn = %v, want book.ErrNotFound", err)
	}
}

// TestBookRepository_GetByIDs covers the batched read every library
// listing goes through: it must return exactly the rows asked for, keyed by
// id, and treat an id with no row as absent rather than an error.
func TestBookRepository_GetByIDs(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	var ids []string
	for i, title := range []string{"Sult", "Pan", "Victoria"} {
		b := &book.Book{
			ISBN:   fmt.Sprintf("978000000010%d", i),
			Title:  title,
			Author: "Knut Hamsun",
			Pages:  200 + i,
			Source: "nb",
		}
		if err := repo.Create(ctx, b); err != nil {
			t.Fatalf("Create %s: %v", title, err)
		}
		ids = append(ids, b.ID)
	}

	got, err := repo.GetByIDs(ctx, append(ids, "11111111-1111-1111-1111-111111111111"))
	if err != nil {
		t.Fatalf("GetByIDs: %v", err)
	}
	if len(got) != len(ids) {
		t.Fatalf("GetByIDs returned %d books, want %d (the unknown id must simply be absent)", len(got), len(ids))
	}
	for _, id := range ids {
		b, ok := got[id]
		if !ok {
			t.Fatalf("GetByIDs is missing id %q", id)
		}
		if b.ID != id || b.Author != "Knut Hamsun" {
			t.Errorf("GetByIDs[%q] = %+v, want the row stored under that id", id, b)
		}
	}

	empty, err := repo.GetByIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Errorf("GetByIDs(nil) = %v, %v, want an empty map and no error", empty, err)
	}
}

func TestBookRepository_CreateDuplicateISBN(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b1 := &book.Book{ISBN: "9780000000003", Title: "Første bok", Author: "Forfatter A", Source: "manual"}
	if err := repo.Create(ctx, b1); err != nil {
		t.Fatalf("Create first book: %v", err)
	}

	b2 := &book.Book{ISBN: "9780000000003", Title: "Andre bok", Author: "Forfatter B", Source: "manual"}
	if err := repo.Create(ctx, b2); !errors.Is(err, book.ErrDuplicateISBN) {
		t.Fatalf("Create duplicate isbn = %v, want book.ErrDuplicateISBN", err)
	}
}

func TestBookRepository_Search(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	seed := []*book.Book{
		{ISBN: "9780000000010", Title: "Harry Potter og de vises stein", Author: "J.K. Rowling", Source: "manual"},
		{ISBN: "9780000000011", Title: "Harry Potter og kammeret hemmelighet", Author: "J.K. Rowling", Source: "manual"},
		{ISBN: "9780000000012", Title: "Snømannen", Author: "Jo Nesbø", Source: "manual"},
	}
	for _, b := range seed {
		if err := repo.Create(ctx, b); err != nil {
			t.Fatalf("seed Create: %v", err)
		}
	}

	// Deliberately misspelled (one dropped letter) to exercise trigram
	// fuzzy matching rather than an exact/substring match. pg_trgm's
	// similarity() compares full-string trigram sets, so a short query like
	// "Hary Poter" against a much longer title falls below the default
	// 0.3 threshold even though it's an obvious human typo — a near-full
	// typo'd title is the realistic/testable case for the % operator.
	const query = "Harry Poter og de vises stein"
	results, err := repo.Search(ctx, query)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("Search for a typo'd title returned no fuzzy matches")
	}
	for _, r := range results {
		if r.Author == "Jo Nesbø" {
			t.Errorf("Search for %q unexpectedly matched %q", query, r.Title)
		}
	}
}

var _ book.Repository = (*BookRepository)(nil)

func TestBookRepository_Swap(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b := &book.Book{ISBN: "9780000000009", Title: "Uten omslag", Author: "Ada", Source: "nb"}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create: %v", err)
	}
	stored, err := repo.GetByID(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}

	next := *stored
	next.CoverURL, next.Pages = "https://c/x.jpg", 120
	if ok, err := repo.Swap(ctx, stored, &next); err != nil || !ok {
		t.Fatalf("Swap (NULL columns match empty old values) = %v, %v", ok, err)
	}
	// stored is stale now: another swap from it must not overwrite.
	stale := *stored
	stale.Publisher = "P"
	if ok, err := repo.Swap(ctx, stored, &stale); err != nil || ok {
		t.Fatalf("stale Swap = %v, %v, want false, nil", ok, err)
	}
	got, err := repo.GetByID(ctx, b.ID)
	if err != nil || got.CoverURL != "https://c/x.jpg" || got.Pages != 120 || got.Publisher != "" {
		t.Fatalf("after swaps = %+v, %v", got, err)
	}
}

// The shelf fields: a text[] column and two optional strings, through
// create, read, update and the compare-and-swap Enrich relies on.
func TestBookRepository_ShelfFieldsRoundTrip(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b := &book.Book{
		ISBN: "9780000000050", Title: "Rødstrupe", Author: "Jo Nesbø", Source: "ark",
		Format: book.FormatPocket, BackCoverURL: "https://example.com/backcover.jpg",
		Categories: []string{"Skjønnlitteratur", "Krimbøker og spenning"},
	}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := repo.GetByISBN(ctx, b.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN: %v", err)
	}
	if got.Format != book.FormatPocket || got.BackCoverURL != b.BackCoverURL {
		t.Errorf("format/back cover = %q/%q", got.Format, got.BackCoverURL)
	}
	if !slices.Equal(got.Categories, b.Categories) {
		t.Errorf("Categories = %v, want %v", got.Categories, b.Categories)
	}

	// A book with none of them reads back empty, not as an empty array
	// that would then differ from what Swap compares against.
	bare := &book.Book{ISBN: "9780000000051", Title: "Uten", Author: "A", Source: "manual"}
	if err := repo.Create(ctx, bare); err != nil {
		t.Fatalf("Create bare: %v", err)
	}
	stored, err := repo.GetByISBN(ctx, bare.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN bare: %v", err)
	}
	if stored.Format != "" || stored.BackCoverURL != "" || len(stored.Categories) != 0 {
		t.Fatalf("a book with no shelf fields read back as %+v", stored)
	}

	// Swap from nothing to something, which is the Enrich path.
	next := *stored
	next.Format = book.FormatInnbundet
	next.Categories = []string{"Sakprosa"}
	swapped, err := repo.Swap(ctx, stored, &next)
	if err != nil || !swapped {
		t.Fatalf("Swap onto empty fields = %v, %v", swapped, err)
	}
	after, _ := repo.GetByISBN(ctx, bare.ISBN)
	if after.Format != book.FormatInnbundet || !slices.Equal(after.Categories, []string{"Sakprosa"}) {
		t.Fatalf("after Swap = %+v", after)
	}

	// And a stale compare-and-swap still loses: `stored` no longer matches
	// the row, categories included.
	again := *stored
	again.Format = book.FormatHeftet
	if swapped, err := repo.Swap(ctx, stored, &again); err != nil || swapped {
		t.Errorf("stale Swap = %v, %v; want false", swapped, err)
	}
}

func TestBookRepository_CoverColorsRoundTrip(t *testing.T) {
	tx := withTx(t)
	repo := NewBookRepository(tx)
	ctx := context.Background()

	b := &book.Book{
		ISBN: "9780000000060", Title: "Rødstrupe", Author: "Jo Nesbø", Source: "ark",
		CoverURL: "https://example.com/front.jpg", BackCoverURL: "https://example.com/back.jpg",
		CoverColors:     []string{"#8b2f2f", "#f0ece4", "#1a1a1a"},
		BackCoverColors: []string{"#f0ece4"},
	}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.GetByISBN(ctx, b.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN: %v", err)
	}
	if !slices.Equal(got.CoverColors, b.CoverColors) {
		t.Errorf("CoverColors = %v, want %v", got.CoverColors, b.CoverColors)
	}
	if !slices.Equal(got.BackCoverColors, b.BackCoverColors) {
		t.Errorf("BackCoverColors = %v, want %v", got.BackCoverColors, b.BackCoverColors)
	}

	// A book with no colours must read back empty rather than as an empty
	// array, or Swap's compare-and-swap would never match it.
	bare := &book.Book{ISBN: "9780000000061", Title: "Uten farger", Author: "A", Source: "manual",
		CoverURL: "https://example.com/front.jpg"}
	if err := repo.Create(ctx, bare); err != nil {
		t.Fatalf("Create bare: %v", err)
	}
	stored, err := repo.GetByISBN(ctx, bare.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN bare: %v", err)
	}
	if len(stored.CoverColors) != 0 || len(stored.BackCoverColors) != 0 {
		t.Fatalf("a book with no colours read back as %+v", stored)
	}

	// Swapping colours onto it is the backfill path.
	next := *stored
	next.CoverColors = []string{"#2040a0"}
	swapped, err := repo.Swap(ctx, stored, &next)
	if err != nil || !swapped {
		t.Fatalf("Swap onto empty colours = %v, %v", swapped, err)
	}
	after, err := repo.GetByISBN(ctx, bare.ISBN)
	if err != nil {
		t.Fatalf("GetByISBN after swap: %v", err)
	}
	if !slices.Equal(after.CoverColors, []string{"#2040a0"}) {
		t.Errorf("CoverColors after swap = %v", after.CoverColors)
	}

	// And a stale compare-and-swap must still lose.
	stale := *stored
	stale.Title = "Noe annet"
	if swapped, err := repo.Swap(ctx, stored, &stale); err != nil || swapped {
		t.Errorf("stale Swap = %v, %v, want false: the colours changed under it", swapped, err)
	}
}
