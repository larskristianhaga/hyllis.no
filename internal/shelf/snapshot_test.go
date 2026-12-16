package shelf_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

// seedEntry puts b in the shared books table and links it to userID with a
// chosen added-at and status — the repositories are used directly because
// Add always stamps the entry with the current time, and the statistics are
// about time.
func seedEntry(t *testing.T, books book.Repository, lib library.Repository, userID string, b book.Book, addedAt time.Time, status string) {
	t.Helper()
	ctx := context.Background()
	if err := books.Create(ctx, &b); err != nil {
		t.Fatalf("seed book %q: %v", b.ISBN, err)
	}
	entry := &library.Entry{UserID: userID, BookID: b.ID, AddedAt: addedAt, Status: status}
	if err := lib.Create(ctx, entry); err != nil {
		t.Fatalf("seed entry for %q: %v", b.ISBN, err)
	}
}

func TestSnapshotStats(t *testing.T) {
	books := book.NewMemoryRepository(nil)
	lib := library.NewMemoryRepository()
	svc := shelf.NewService(books, lib, library.NewMemoryShelfRepository(), user.NewMemoryRepository(), slog.New(slog.NewTextHandler(io.Discard, nil)))

	loc := time.FixedZone("CET", 1*60*60)
	now := time.Date(2026, 12, 15, 23, 30, 0, 0, loc)

	// Two books added today, one three days ago, one two months ago.
	seedEntry(t, books, lib, "alice", book.Book{
		ISBN: "9788202000001", Title: "Sult", Author: "Knut Hamsun",
		Year: 1890, Pages: 240, CoverURL: "https://example.test/sult.jpg", Source: "nb",
	}, now.Add(-2*time.Hour), library.StatusRead)
	seedEntry(t, books, lib, "alice", book.Book{
		ISBN: "9788202000002", Title: "Markens grøde", Author: "knut hamsun",
		Year: 1917, Pages: 420, Source: "nb",
	}, now.Add(-6*time.Hour), library.StatusReading)
	seedEntry(t, books, lib, "alice", book.Book{
		ISBN: "9788202000003", Title: "Rødstrupe", Author: "Jo Nesbø",
		Year: 2000, Pages: 451, CoverURL: "https://example.test/rodstrupe.jpg", Source: "google_books",
	}, now.AddDate(0, 0, -3), "")
	seedEntry(t, books, lib, "alice", book.Book{
		ISBN: "9788202000004", Title: "Uten år", Author: "Ukjent Forfatter", Source: "manual",
	}, now.AddDate(0, -2, 0), library.StatusUnread)

	// Bob's book must not show up in Alice's numbers.
	seedEntry(t, books, lib, "bob", book.Book{
		ISBN: "9788202000005", Title: "Bobs bok", Author: "Bob", Year: 2024, Pages: 100, Source: "manual",
	}, now, library.StatusRead)

	snap, err := svc.Snapshot(context.Background(), "alice", 2, now)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	st := snap.Stats
	want := shelf.Stats{
		Total: 4, Unread: 2, Reading: 1, Read: 1,
		Pages: 1111, Authors: 3,
		TopAuthor: "Knut Hamsun", TopAuthorCount: 2,
		OldestYear: 1890, NewestYear: 2000,
		AddedToday: 2, AddedThisWeek: 3,
		NoCover: 2,
	}
	want.LastAdded = st.LastAdded // checked separately
	if st != want {
		t.Errorf("stats =\n%+v\nwant\n%+v", st, want)
	}
	if got := st.LastAdded; !got.Equal(now.Add(-2 * time.Hour)) {
		t.Errorf("LastAdded = %v, want %v", got, now.Add(-2*time.Hour))
	}

	// Recent is the newest entries first, capped at the asked-for count.
	if len(snap.Recent) != 2 {
		t.Fatalf("Recent has %d items, want 2", len(snap.Recent))
	}
	if snap.Recent[0].Book.Title != "Sult" || snap.Recent[1].Book.Title != "Markens grøde" {
		t.Errorf("Recent = %q, %q", snap.Recent[0].Book.Title, snap.Recent[1].Book.Title)
	}
	// An entry's id is its library entry id, never the shared book's.
	if snap.Recent[0].ID == "" || snap.Recent[0].ID == snap.Recent[0].Book.ID {
		t.Errorf("Recent[0].ID = %q, book id %q", snap.Recent[0].ID, snap.Recent[0].Book.ID)
	}
}

// "Today" follows the time zone the caller passes, not UTC: a book added at
// 00:30 Oslo time was added today even though it is still yesterday in UTC.
func TestSnapshotTodayUsesCallersZone(t *testing.T) {
	books := book.NewMemoryRepository(nil)
	lib := library.NewMemoryRepository()
	svc := shelf.NewService(books, lib, library.NewMemoryShelfRepository(), user.NewMemoryRepository(), slog.New(slog.NewTextHandler(io.Discard, nil)))

	loc := time.FixedZone("CET", 1*60*60)
	addedUTC := time.Date(2026, 12, 14, 23, 30, 0, 0, time.UTC) // 00:30 on the 15th in CET
	seedEntry(t, books, lib, "alice", book.Book{
		ISBN: "9788202000001", Title: "Natta", Author: "Natt Forfatter", Source: "manual",
	}, addedUTC, library.StatusUnread)

	snap, err := svc.Snapshot(context.Background(), "alice", 4, time.Date(2026, 12, 15, 9, 0, 0, 0, loc))
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.Stats.AddedToday != 1 {
		t.Errorf("AddedToday = %d, want 1", snap.Stats.AddedToday)
	}
}

func TestSnapshotEmptyLibrary(t *testing.T) {
	svc := newService()
	snap, err := svc.Snapshot(context.Background(), "nobody", 4, time.Now())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Recent) != 0 {
		t.Errorf("Recent = %+v, want none", snap.Recent)
	}
	if (snap.Stats != shelf.Stats{}) {
		t.Errorf("stats = %+v, want zero", snap.Stats)
	}
}
