package book

import "slices"

// Enrich merges a lookup result (found) into the stored, shared row for the
// same ISBN (stored), so that one user's scan improves the book for every
// user who owns it. It returns the merged book and whether anything changed.
//
// The rules:
//   - found must come from a lookup provider; a "manual" (or source-less)
//     book never changes a stored row, so a user's own typing can't
//     rewrite metadata other users see.
//   - A stored "manual" row is replaced by the provider's data: every
//     non-empty field in found wins, and the source becomes found's. The
//     book was typed in by hand because every provider missed it; now one
//     knows it, its data is the better answer for everyone.
//   - Any other stored row only has its empty fields filled. Existing
//     values are never overwritten.
//
// ID, ISBN and CreatedAt always stay stored's.
func Enrich(stored, found Book) (Book, bool) {
	if found.Source == "" || found.Source == "manual" {
		return stored, false
	}
	merged := stored
	replace := stored.Source == "manual"

	str := func(dst *string, src string) {
		if src != "" && (replace || *dst == "") {
			*dst = src
		}
	}
	num := func(dst *int, src int) {
		if src != 0 && (replace || *dst == 0) {
			*dst = src
		}
	}
	str(&merged.Title, found.Title)
	str(&merged.Author, found.Author)
	str(&merged.Publisher, found.Publisher)
	num(&merged.Year, found.Year)
	str(&merged.CoverURL, found.CoverURL)
	str(&merged.Language, found.Language)
	num(&merged.Pages, found.Pages)
	str(&merged.Format, found.Format)
	str(&merged.BackCoverURL, found.BackCoverURL)
	strs := func(dst *[]string, src []string) {
		if len(src) > 0 && (replace || len(*dst) == 0) {
			*dst = slices.Clone(src)
		}
	}
	strs(&merged.Categories, found.Categories)
	strs(&merged.CoverColors, found.CoverColors)
	strs(&merged.BackCoverColors, found.BackCoverColors)
	if replace {
		merged.Source = found.Source
	}
	merged.Sources = nil
	return merged, !sameMetadata(stored, merged)
}

// sameMetadata reports whether a and b hold the same stored metadata.
func sameMetadata(a, b Book) bool {
	return a.Title == b.Title && a.Author == b.Author && a.Publisher == b.Publisher &&
		a.Year == b.Year && a.CoverURL == b.CoverURL && a.Language == b.Language &&
		a.Pages == b.Pages && a.Format == b.Format && a.BackCoverURL == b.BackCoverURL &&
		slices.Equal(a.Categories, b.Categories) &&
		slices.Equal(a.CoverColors, b.CoverColors) &&
		slices.Equal(a.BackCoverColors, b.BackCoverColors) && a.Source == b.Source
}

// Incomplete reports whether a lookup could still improve b: it was typed
// in by hand, or lacks a field providers may know (cover, publisher, ...).
//
// Format is in this list even though only the Norwegian booksellers report
// it, because rescanning is the one way a book saved before we asked for
// bindings gets its height. The cost of being wrong is small: a rescan is
// something the user chose to do, and the lookup behind it is normally a
// cache hit. BackCoverURL and Categories are deliberately left out — they
// feed work that doesn't exist yet, and are not worth a lookup of their
// own. The cover colours are left out for the same reason, and for one
// more: they are derived from an image we usually already have the URL of,
// so a lookup is the wrong tool for filling them (see internal/backfill,
// which has its own reason to revisit a row).
func (b Book) Incomplete() bool {
	return b.Source == "manual" || b.Title == "" || b.Author == "" || b.Publisher == "" ||
		b.Year == 0 || b.CoverURL == "" || b.Language == "" || b.Pages == 0 || b.Format == ""
}
