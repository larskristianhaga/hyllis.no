package shelf

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/fuzzy"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

// Service implements the bookshelf operations on top of the repositories.
type Service struct {
	books   book.Repository
	library library.Repository
	users   user.Repository
	log     *slog.Logger
}

// NewService builds a Service.
func NewService(books book.Repository, lib library.Repository, users user.Repository, log *slog.Logger) *Service {
	return &Service{books: books, library: lib, users: users, log: log}
}

// --- profile ---------------------------------------------------------

// Profile returns userID's profile mirror, or ErrNotFound before the first
// SyncProfile.
func (s *Service) Profile(ctx context.Context, userID string) (*Profile, error) {
	u, err := s.users.GetByID(ctx, userID)
	if errors.Is(err, user.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &Profile{ID: u.ID, Email: u.Email, DisplayName: u.DisplayName}, nil
}

// SyncProfile upserts the local profile mirror for a just-authenticated
// Supabase user. id and email must come from the verified session; an
// empty displayName falls back to the email.
func (s *Service) SyncProfile(ctx context.Context, userID, email, displayName string) error {
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = email
	}
	return s.users.Upsert(ctx, &user.User{ID: userID, Email: email, DisplayName: name})
}

// --- library ---------------------------------------------------------

// List filters, sorts and paginates userID's library. Search is always
// local — never an external call.
func (s *Service) List(ctx context.Context, userID string, opts ListOptions) (*Page, error) {
	rows, err := s.userRows(ctx, userID)
	if err != nil {
		return nil, err
	}
	p := pageOf(rows, normalizeListOptions(opts))
	return &p, nil
}

// Get returns userID's entry by its entry id, or ErrNotFound.
func (s *Service) Get(ctx context.Context, userID, entryID string) (*Item, error) {
	row, err := s.ownedRow(ctx, userID, entryID)
	if err != nil {
		return nil, notFound(err)
	}
	it := row.item()
	return &it, nil
}

// GetByISBN returns userID's entry for the book with this ISBN, or
// ErrNotFound if they don't own it.
func (s *Service) GetByISBN(ctx context.Context, userID, isbn string) (*Item, error) {
	b, err := s.books.GetByISBN(ctx, isbn)
	if err != nil {
		return nil, notFound(err)
	}
	e, err := s.library.GetByUserAndBook(ctx, userID, b.ID)
	if err != nil {
		return nil, notFound(err)
	}
	it := libraryRow{Book: b, Entry: e}.item()
	return &it, nil
}

// enrichAttempts bounds Enrich's compare-and-swap retries.
const enrichAttempts = 3

// Enrich lets scans help each other: it merges found — a book the lookup
// API just resolved, never anything a user typed or uploaded — into the
// shared books row for the same ISBN (see book.Enrich), so a cover or other
// field found by one user's scan shows up for everyone who owns the book.
// It returns the stored book after merging, ErrNotFound if no one has the
// ISBN yet (nothing to enrich; the save path creates the row), or the
// stored book unchanged when found adds nothing.
func (s *Service) Enrich(ctx context.Context, found book.Book) (*book.Book, error) {
	found.ISBN = strings.TrimSpace(found.ISBN)
	if !validSource(found.Source) {
		return nil, ErrInvalidBook
	}
	for range enrichAttempts {
		stored, err := s.books.GetByISBN(ctx, found.ISBN)
		if err != nil {
			return nil, notFound(err)
		}
		merged, changed := book.Enrich(*stored, found)
		if !changed {
			return stored, nil
		}
		swapped, err := s.books.Swap(ctx, stored, &merged)
		if err != nil {
			return nil, err
		}
		if swapped {
			s.log.Info("shelf: enriched shared book", "isbn", found.ISBN, "from", found.Source,
				"was_manual", stored.Source == "manual", "added_cover", stored.CoverURL == "" && merged.CoverURL != "")
			return &merged, nil
		}
	}
	// Someone kept changing the row under us; it's being enriched anyway.
	stored, err := s.books.GetByISBN(ctx, found.ISBN)
	if err != nil {
		return nil, notFound(err)
	}
	return stored, nil
}

// Add validates req and adds it to userID's library, or returns their
// existing entry with Existed=true if they already have the book.
func (s *Service) Add(ctx context.Context, userID string, req AddRequest) (*AddResult, error) {
	if err := validateAdd(&req); err != nil {
		return nil, err
	}
	row, existed, err := s.save(ctx, userID, req)
	if err != nil {
		return nil, err
	}
	return &AddResult{Item: row.item(), Existed: existed}, nil
}

// Import adds many books at once using only the data given — no external
// lookups. Invalid or failing items are counted as skipped.
func (s *Service) Import(ctx context.Context, userID string, items []AddRequest) (*ImportResult, error) {
	if len(items) > MaxImportItems {
		return nil, ErrTooManyItems
	}
	var res ImportResult
	for _, item := range items {
		if validateAdd(&item) != nil {
			res.Skipped++
			continue
		}
		_, existed, err := s.save(ctx, userID, item)
		switch {
		case err != nil:
			s.log.Error("import: failed to save book", "isbn", item.Book.ISBN, "error", err)
			res.Skipped++
		case existed:
			res.Existing++
		default:
			res.Added++
		}
	}
	return &res, nil
}

// Update edits the reading status, notes and location of userID's entry.
func (s *Service) Update(ctx context.Context, userID, entryID string, u EntryUpdate) (*Item, error) {
	row, err := s.ownedRow(ctx, userID, entryID)
	if err != nil {
		return nil, notFound(err)
	}

	u.Notes, u.Location = strings.TrimSpace(u.Notes), strings.TrimSpace(u.Location)
	switch {
	case !library.ValidStatus(u.Status):
		return nil, ErrInvalidStatus
	case utf8.RuneCountInString(u.Notes) > MaxNotesLen:
		return nil, ErrNotesTooLong
	case utf8.RuneCountInString(u.Location) > MaxLocationLen:
		return nil, ErrLocationTooLong
	}

	row.Entry.Status, row.Entry.Notes, row.Entry.Location = u.Status, u.Notes, u.Location
	if err := s.library.Update(ctx, row.Entry); err != nil {
		return nil, err
	}
	it := row.item()
	return &it, nil
}

// Delete removes userID's entry (never the shared book row).
func (s *Service) Delete(ctx context.Context, userID, entryID string) error {
	row, err := s.ownedRow(ctx, userID, entryID)
	if err != nil {
		return notFound(err)
	}
	return notFound(s.library.Delete(ctx, row.Entry.ID))
}

// --- domain logic ------------------------------------------------------

// libraryRow pairs a library entry with the (shared) book it points at.
type libraryRow struct {
	Book  *book.Book
	Entry *library.Entry
}

func (row libraryRow) item() Item {
	status := row.Entry.Status
	if !library.ValidStatus(status) {
		status = library.StatusUnread
	}
	return Item{
		ID:       row.Entry.ID,
		AddedAt:  row.Entry.AddedAt,
		Status:   status,
		Notes:    row.Entry.Notes,
		Location: row.Entry.Location,
		Book:     *row.Book,
	}
}

// notFound maps the repositories' not-found errors to ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, library.ErrNotFound) || errors.Is(err, book.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// validateAdd normalizes req in place and reports the first problem.
func validateAdd(req *AddRequest) error {
	b := &req.Book
	b.ID = ""
	b.ISBN = strings.TrimSpace(b.ISBN)
	b.Title = strings.TrimSpace(b.Title)
	b.Author = strings.TrimSpace(b.Author)
	b.Publisher = strings.TrimSpace(b.Publisher)
	b.CoverURL = strings.TrimSpace(b.CoverURL)
	b.Language = strings.TrimSpace(b.Language)
	if b.Source == "" {
		b.Source = "manual"
	}
	if req.Status == "" {
		req.Status = library.StatusUnread
	}
	req.Notes, req.Location = strings.TrimSpace(req.Notes), strings.TrimSpace(req.Location)

	switch {
	case !book.ValidEAN13(b.ISBN):
		return ErrInvalidISBN
	case b.Title == "" || b.Author == "":
		return ErrInvalidBook
	case !validSource(b.Source):
		return ErrInvalidBook
	case !library.ValidStatus(req.Status):
		return ErrInvalidStatus
	case utf8.RuneCountInString(req.Notes) > MaxNotesLen:
		return ErrNotesTooLong
	case utf8.RuneCountInString(req.Location) > MaxLocationLen:
		return ErrLocationTooLong
	}
	return nil
}

// validSource mirrors the check constraint on books.source (migrations
// 000005, 000006 and 000010–000014).
func validSource(s string) bool {
	switch s {
	case "google_books", "open_library", "nb", "bibliotekenes", "norli", "ark", "platekompaniet", "boktyven", "cappelen_damm", "manual":
		return true
	}
	return false
}

// save persists a resolved-but-not-yet-saved book and links it into
// userID's library. If the ISBN already exists (the books table is shared
// between users), it reuses that row instead of creating a duplicate. If
// the user already has the book (double-scan/double-submit), it returns
// their existing entry with existed=true instead of erroring. req's
// status/notes/location apply only to a newly created entry.
func (s *Service) save(ctx context.Context, userID string, req AddRequest) (libraryRow, bool, error) {
	b := req.Book
	if err := s.books.Create(ctx, &b); err != nil {
		if !errors.Is(err, book.ErrDuplicateISBN) {
			return libraryRow{}, false, err
		}
		existing, err := s.books.GetByISBN(ctx, b.ISBN)
		if err != nil {
			return libraryRow{}, false, err
		}
		b = *existing
	}

	entry := &library.Entry{UserID: userID, BookID: b.ID, Status: req.Status, Notes: req.Notes, Location: req.Location}
	existed := false
	if err := s.library.Create(ctx, entry); err != nil {
		if !errors.Is(err, library.ErrDuplicateEntry) {
			return libraryRow{}, false, err
		}
		existing, err := s.library.GetByUserAndBook(ctx, userID, b.ID)
		if err != nil {
			return libraryRow{}, false, err
		}
		entry, existed = existing, true
	}
	return libraryRow{Book: &b, Entry: entry}, existed, nil
}

// ownedRow resolves a library entry id into its entry + book, returning
// library.ErrNotFound if it doesn't exist or doesn't belong to userID.
func (s *Service) ownedRow(ctx context.Context, userID, entryID string) (libraryRow, error) {
	entry, err := s.library.GetByID(ctx, entryID)
	if err != nil {
		return libraryRow{}, err
	}
	if entry.UserID != userID {
		return libraryRow{}, library.ErrNotFound
	}
	b, err := s.books.GetByID(ctx, entry.BookID)
	if err != nil {
		return libraryRow{}, err
	}
	return libraryRow{Book: b, Entry: entry}, nil
}

// userRows lists userID's library newest-added-first (see
// library.Repository.ListByUser), with each entry's book resolved.
func (s *Service) userRows(ctx context.Context, userID string) ([]libraryRow, error) {
	entries, err := s.library.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]libraryRow, 0, len(entries))
	for _, e := range entries {
		b, err := s.books.GetByID(ctx, e.BookID)
		if err != nil {
			s.log.Error("failed to resolve library entry's book", "entry_id", e.ID, "book_id", e.BookID, "error", err)
			continue
		}
		out = append(out, libraryRow{Book: b, Entry: e})
	}
	return out, nil
}

// normalizeListOptions replaces unknown or out-of-range options with their
// defaults.
func normalizeListOptions(o ListOptions) ListOptions {
	o.Q = strings.TrimSpace(o.Q)
	switch o.Field {
	case FieldTitle, FieldAuthor, FieldPublisher:
	default:
		o.Field = FieldAll
	}
	switch o.Sort {
	case SortNewest, SortOldest, SortTitle, SortAuthor:
	default:
		o.Sort = SortNewest
	}
	o.Page = min(max(o.Page, 1), 10000)
	switch {
	case o.PerPage == 0:
		o.PerPage = DefaultPerPage
	case o.PerPage > 1000:
		o.PerPage = 1000
	}
	return o
}

// pageOf filters, sorts and paginates rows (newest-added-first) per opts.
// Q fuzzily matches title, author and publisher together; Field is a wholly
// separate, display-only filter (see ListOptions).
func pageOf(rows []libraryRow, opts ListOptions) Page {
	matches := make([]Item, 0, len(rows))
	for _, row := range rows {
		b := row.Book
		if opts.Q != "" && !fuzzy.Match(b.Title+" "+b.Author+" "+b.Publisher, opts.Q) {
			continue
		}
		if !passesFieldFilter(b, opts.Field) {
			continue
		}
		matches = append(matches, row.item())
	}
	sortItems(matches, opts.Sort)

	page := Page{Items: []Item{}, Total: len(rows), Matches: len(matches)}
	if opts.PerPage < 0 {
		page.Items = matches
		return page
	}
	start := (opts.Page - 1) * opts.PerPage
	if start < len(matches) {
		end := min(start+opts.PerPage, len(matches))
		page.Items = matches[start:end]
		if end < len(matches) {
			page.NextPage = opts.Page + 1
		}
	}
	return page
}

// sortItems orders items in place. The input is newest-added-first and the
// sort is stable, so ties keep that deterministic order.
func sortItems(items []Item, order string) {
	switch order {
	case SortOldest:
		slices.Reverse(items)
	case SortTitle:
		slices.SortStableFunc(items, func(a, b Item) int {
			return strings.Compare(strings.ToLower(a.Book.Title), strings.ToLower(b.Book.Title))
		})
	case SortAuthor:
		slices.SortStableFunc(items, func(a, b Item) int {
			return strings.Compare(strings.ToLower(a.Book.Author), strings.ToLower(b.Book.Author))
		})
	}
}

func passesFieldFilter(b *book.Book, field string) bool {
	switch field {
	case FieldTitle:
		return b.Title != ""
	case FieldAuthor:
		return b.Author != ""
	case FieldPublisher:
		return b.Publisher != ""
	default:
		return true
	}
}

// Snapshot returns the newest recent entries of userID's library (newest
// added first) together with statistics for all of it. now decides what
// "today" and "this week" mean in Stats, and should be in the viewer's time
// zone; the entries' timestamps are reported in its location.
func (s *Service) Snapshot(ctx context.Context, userID string, recent int, now time.Time) (*Snapshot, error) {
	rows, err := s.userRows(ctx, userID)
	if err != nil {
		return nil, err
	}
	page := pageOf(rows, normalizeListOptions(ListOptions{PerPage: recent}))
	return &Snapshot{Recent: page.Items, Stats: statsOf(rows, now)}, nil
}

// authorTally counts one author's books, keyed case-insensitively, keeping
// the spelling to display them under.
type authorTally struct {
	name  string
	count int
}

// statsOf summarizes rows (newest-added-first, see userRows) as of now.
func statsOf(rows []libraryRow, now time.Time) Stats {
	st := Stats{Total: len(rows)}
	weekAgo := now.AddDate(0, 0, -7)
	byAuthor := make(map[string]authorTally, len(rows))

	for _, row := range rows {
		b := row.Book
		switch row.Entry.Status {
		case library.StatusReading:
			st.Reading++
		case library.StatusRead:
			st.Read++
		default:
			// Unknown or empty statuses read as unread, exactly as item() does.
			st.Unread++
		}

		if b.Pages > 0 {
			st.Pages += b.Pages
		}
		if b.CoverURL == "" {
			st.NoCover++
		}
		if author := strings.TrimSpace(b.Author); author != "" {
			key := strings.ToLower(author)
			tally, seen := byAuthor[key]
			if !seen {
				// rows are newest-first, so this is how the author is
				// spelled on their most recently added book.
				tally.name = author
			}
			tally.count++
			byAuthor[key] = tally
			// Only a strict increase moves the top spot, so a tie keeps the
			// author whose newest book is newest.
			if tally.count > st.TopAuthorCount {
				st.TopAuthor, st.TopAuthorCount = tally.name, tally.count
			}
		}
		if b.Year > 0 {
			if st.OldestYear == 0 || b.Year < st.OldestYear {
				st.OldestYear = b.Year
			}
			if b.Year > st.NewestYear {
				st.NewestYear = b.Year
			}
		}

		added := row.Entry.AddedAt.In(now.Location())
		if sameDay(added, now) {
			st.AddedToday++
		}
		if added.After(weekAgo) {
			st.AddedThisWeek++
		}
		if added.After(st.LastAdded) {
			st.LastAdded = added
		}
	}

	st.Authors = len(byAuthor)
	return st
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}
