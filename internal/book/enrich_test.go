package book

import (
	"context"
	"testing"
)

func TestEnrich_FillsOnlyEmptyFields(t *testing.T) {
	stored := Book{ID: "id1", ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun", Year: 1890, Source: "nb"}
	found := Book{ISBN: "9788202000001", Title: "Sult (pocket)", Author: "Hamsun, Knut", Year: 2001,
		CoverURL: "https://c/sult.jpg", Publisher: "Gyldendal", Source: "norli"}

	got, changed := Enrich(stored, found)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	want := Book{ID: "id1", ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun", Year: 1890,
		CoverURL: "https://c/sult.jpg", Publisher: "Gyldendal", Source: "nb"}
	if !sameMetadata(got, want) || got.ID != want.ID || got.ISBN != want.ISBN {
		t.Fatalf("Enrich = %+v\nwant     %+v", got, want)
	}
}

func TestEnrich_ReplacesManualRow(t *testing.T) {
	stored := Book{ID: "id1", ISBN: "9788202000001", Title: "sult", Author: "hamsun", Pages: 10, Source: "manual"}
	found := Book{ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun", CoverURL: "https://c", Source: "nb"}

	got, changed := Enrich(stored, found)
	want := Book{ID: "id1", ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun", Pages: 10, CoverURL: "https://c", Source: "nb"}
	if !changed || !sameMetadata(got, want) || got.ID != want.ID {
		t.Fatalf("Enrich = %+v, %v\nwant     %+v", got, changed, want)
	}
}

func TestEnrich_NeverFromManualOrNoChange(t *testing.T) {
	stored := Book{ISBN: "1", Title: "T", Author: "A", Source: "nb"}
	if _, changed := Enrich(stored, Book{Title: "X", CoverURL: "https://evil", Source: "manual"}); changed {
		t.Fatal("a manual book must never change a stored row")
	}
	if _, changed := Enrich(stored, Book{CoverURL: "https://evil"}); changed {
		t.Fatal("a source-less book must never change a stored row")
	}
	if _, changed := Enrich(stored, Book{Title: "Other", Author: "Other", Source: "nb"}); changed {
		t.Fatal("nothing empty to fill, want unchanged")
	}
}

func TestMemoryRepository_Swap(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRepository(nil)
	b := &Book{ISBN: "1", Title: "T", Author: "A", Source: "nb"}
	if err := r.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	next := *b
	next.CoverURL = "https://c"
	if ok, err := r.Swap(ctx, b, &next); !ok || err != nil {
		t.Fatalf("Swap = %v, %v", ok, err)
	}
	// b is now stale: a second swap from it must fail.
	other := *b
	other.Publisher = "P"
	if ok, err := r.Swap(ctx, b, &other); ok || err != nil {
		t.Fatalf("stale Swap = %v, %v, want false, nil", ok, err)
	}
	got, _ := r.GetByISBN(ctx, "1")
	if got.CoverURL != "https://c" || got.Publisher != "" {
		t.Fatalf("after swaps = %+v", got)
	}
}
