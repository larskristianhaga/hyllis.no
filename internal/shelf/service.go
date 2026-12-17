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
	"github.com/larskristianhaga/hyllis.no/internal/palette"
	"github.com/larskristianhaga/hyllis.no/internal/user"
)

// Service implements the bookshelf operations on top of the repositories.
type Service struct {
	books   book.Repository
	library library.Repository
	shelves library.ShelfRepository
	users   user.Repository
	log     *slog.Logger
}

// NewService builds a Service.
func NewService(books book.Repository, lib library.Repository, shelves library.ShelfRepository, users user.Repository, log *slog.Logger) *Service {
	return &Service{books: books, library: lib, shelves: shelves, users: users, log: log}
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

// AllBooks returns every shared book row. It is the one read in this
// service that is not scoped to a user, because the books table is shared
// by all of them: it backs the backfill job, which re-resolves rows that
// are missing something. Nothing user-facing should call it — a user's own
// shelf is List.
func (s *Service) AllBooks(ctx context.Context) ([]*book.Book, error) {
	return s.books.List(ctx)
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

// Update edits the reading status and notes of userID's entry.
func (s *Service) Update(ctx context.Context, userID, entryID string, u EntryUpdate) (*Item, error) {
	row, err := s.ownedRow(ctx, userID, entryID)
	if err != nil {
		return nil, notFound(err)
	}

	u.Notes = strings.TrimSpace(u.Notes)
	switch {
	case !library.ValidStatus(u.Status):
		return nil, ErrInvalidStatus
	case utf8.RuneCountInString(u.Notes) > MaxNotesLen:
		return nil, ErrNotesTooLong
	}

	row.Entry.Status, row.Entry.Notes = u.Status, u.Notes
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

// libraryRow pairs a library entry with the (shared) book it points at.
type libraryRow struct {
	Book  *book.Book
	Entry *library.Entry
}

// entryStatus is an entry's reading status, with anything unrecognised
// (including the empty status older rows carry) read as unread.
func entryStatus(e *library.Entry) string {
	if library.ValidStatus(e.Status) {
		return e.Status
	}
	return library.StatusUnread
}

func (row libraryRow) item() Item {
	return Item{
		ID:      row.Entry.ID,
		AddedAt: row.Entry.AddedAt,
		Status:  entryStatus(row.Entry),
		Notes:   row.Entry.Notes,
		ShelfID: row.Entry.ShelfID,
		Book:    *row.Book,
	}
}

// --- physical shelves --------------------------------------------------

// Shelves returns userID's shelves with the books standing on each, plus
// the books they own but haven't placed anywhere.
//
// A book whose shelf_id points at a shelf that no longer exists counts as
// unplaced, so deleting a shelf can never hide a book: Postgres clears the
// reference itself (ON DELETE SET NULL), but the in-memory repository used
// for local development doesn't, and either way a book you own has to show
// up on this page somewhere.
func (s *Service) Shelves(ctx context.Context, userID string) (*Board, error) {
	shelves, err := s.shelves.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.userRows(ctx, userID)
	if err != nil {
		return nil, err
	}

	board := &Board{Shelves: make([]ShelfView, 0, len(shelves))}
	at := make(map[string]int, len(shelves))
	for _, sh := range shelves {
		at[sh.ID] = len(board.Shelves)
		board.Shelves = append(board.Shelves, ShelfView{ID: sh.ID, Name: sh.Name, Position: sh.Position})
	}

	// userRows is newest-added-first, which is the order Unplaced wants;
	// the shelves re-sort their own books by SortIndex below.
	for _, row := range rows {
		i, ok := at[row.Entry.ShelfID]
		if !ok {
			board.Unplaced = append(board.Unplaced, row.item())
			continue
		}
		board.Shelves[i].Items = append(board.Shelves[i].Items, row.item())
	}
	for i := range board.Shelves {
		sortByPlacement(board.Shelves[i].Items, rows)
	}
	return board, nil
}

// sortByPlacement orders one shelf's books left to right by their
// SortIndex, falling back to the entry id so the order is stable even if
// two books somehow share an index.
func sortByPlacement(items []Item, rows []libraryRow) {
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		index[row.Entry.ID] = row.Entry.SortIndex
	}
	slices.SortFunc(items, func(a, b Item) int {
		if d := index[a.ID] - index[b.ID]; d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// CreateShelf adds an empty shelf at the bottom of userID's shelves.
func (s *Service) CreateShelf(ctx context.Context, userID, name string) (*ShelfView, error) {
	name, err := validShelfName(name)
	if err != nil {
		return nil, err
	}
	existing, err := s.shelves.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(existing) >= MaxShelves {
		return nil, ErrTooManyShelves
	}

	position := 0
	if n := len(existing); n > 0 {
		position = existing[n-1].Position + 1
	}
	sh := &library.Shelf{UserID: userID, Name: name, Position: position}
	if err := s.shelves.Create(ctx, sh); err != nil {
		if errors.Is(err, library.ErrDuplicateShelf) {
			return nil, ErrDuplicateShelf
		}
		return nil, err
	}
	return &ShelfView{ID: sh.ID, Name: sh.Name, Position: sh.Position}, nil
}

// RenameShelf renames userID's shelf.
func (s *Service) RenameShelf(ctx context.Context, userID, shelfID, name string) (*ShelfView, error) {
	name, err := validShelfName(name)
	if err != nil {
		return nil, err
	}
	sh, err := s.ownedShelf(ctx, userID, shelfID)
	if err != nil {
		return nil, err
	}
	sh.Name = name
	if err := s.shelves.Update(ctx, sh); err != nil {
		if errors.Is(err, library.ErrDuplicateShelf) {
			return nil, ErrDuplicateShelf
		}
		return nil, notFound(err)
	}
	return &ShelfView{ID: sh.ID, Name: sh.Name, Position: sh.Position}, nil
}

// DeleteShelf removes userID's shelf. The books on it stay in the library
// and become unplaced — a shelf is a way to arrange books, never a
// container that owns them.
func (s *Service) DeleteShelf(ctx context.Context, userID, shelfID string) error {
	sh, err := s.ownedShelf(ctx, userID, shelfID)
	if err != nil {
		return err
	}
	return notFound(s.shelves.Delete(ctx, sh.ID))
}

// Place puts userID's entry at the far right of shelfID, taking it off
// whatever shelf it was on. An empty shelfID just takes it off its shelf.
func (s *Service) Place(ctx context.Context, userID, shelfID, entryID string) error {
	if _, err := s.ownedRow(ctx, userID, entryID); err != nil {
		return notFound(err)
	}
	if shelfID == "" {
		return s.library.Place(ctx, userID, "", []string{entryID})
	}
	order, err := s.shelfOrder(ctx, userID, shelfID)
	if err != nil {
		return err
	}
	order = append(slices.DeleteFunc(order, func(id string) bool { return id == entryID }), entryID)
	return s.library.Place(ctx, userID, shelfID, order)
}

// Shift moves userID's entry one step left (delta -1) or right (delta +1)
// along its shelf. Moving past either end does nothing.
func (s *Service) Shift(ctx context.Context, userID, entryID string, delta int) error {
	row, err := s.ownedRow(ctx, userID, entryID)
	if err != nil {
		return notFound(err)
	}
	if row.Entry.ShelfID == "" {
		return ErrNotOnShelf
	}
	order, err := s.shelfOrder(ctx, userID, row.Entry.ShelfID)
	if err != nil {
		return err
	}
	from := slices.Index(order, entryID)
	to := from + delta
	if from < 0 || to < 0 || to >= len(order) {
		return nil
	}
	order[from], order[to] = order[to], order[from]
	return s.library.Place(ctx, userID, row.Entry.ShelfID, order)
}

// shelfOrder returns the entry ids currently on shelfID, left to right. It
// goes through Shelves so the ordering rules live in exactly one place.
func (s *Service) shelfOrder(ctx context.Context, userID, shelfID string) ([]string, error) {
	board, err := s.Shelves(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, sh := range board.Shelves {
		if sh.ID != shelfID {
			continue
		}
		ids := make([]string, 0, len(sh.Items))
		for _, it := range sh.Items {
			ids = append(ids, it.ID)
		}
		return ids, nil
	}
	return nil, ErrNotFound
}

// ownedShelf resolves a shelf id into its row, returning ErrNotFound if it
// doesn't exist or isn't userID's — the two are indistinguishable on
// purpose, as for entries.
func (s *Service) ownedShelf(ctx context.Context, userID, shelfID string) (*library.Shelf, error) {
	sh, err := s.shelves.GetByID(ctx, shelfID)
	if err != nil {
		return nil, notFound(err)
	}
	if sh.UserID != userID {
		return nil, ErrNotFound
	}
	return sh, nil
}

// validShelfName trims and checks a shelf name.
func validShelfName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", ErrShelfNameRequired
	case utf8.RuneCountInString(name) > MaxShelfName:
		return "", ErrShelfNameTooLong
	}
	return name, nil
}

// --- domain logic ------------------------------------------------------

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
	b.BackCoverURL = strings.TrimSpace(b.BackCoverURL)
	b.Language = strings.TrimSpace(b.Language)
	b.Format = strings.TrimSpace(b.Format)
	b.Categories = cleanCategories(b.Categories)
	b.CoverColors = cleanColors(b.CoverColors)
	b.BackCoverColors = cleanColors(b.BackCoverColors)
	if b.Source == "" {
		b.Source = "manual"
	}
	if req.Status == "" {
		req.Status = library.StatusUnread
	}
	req.Notes = strings.TrimSpace(req.Notes)

	switch {
	case !book.ValidEAN13(b.ISBN):
		return ErrInvalidISBN
	case b.Title == "" || b.Author == "":
		return ErrInvalidBook
	case !validSource(b.Source):
		return ErrInvalidBook
	case !book.ValidFormat(b.Format):
		return ErrInvalidBook
	case !library.ValidStatus(req.Status):
		return ErrInvalidStatus
	case utf8.RuneCountInString(req.Notes) > MaxNotesLen:
		return ErrNotesTooLong
	}
	return nil
}

// cleanColors keeps only well-formed "#rrggbb" values, drops duplicates
// and caps the list. Like cleanCategories this runs on the save path,
// where the values arrive through a form and are therefore user input,
// whatever they were when internal/palette produced them.
func cleanColors(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(in), palette.MaxColors))
	seen := make(map[string]bool, len(in))
	for _, c := range in {
		c = strings.ToLower(strings.TrimSpace(c))
		if !palette.Valid(c) || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
		if len(out) == palette.MaxColors {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cleanCategories trims, drops blanks and duplicates, and bounds both the
// number of labels and their length — this runs on the save path, where
// the values come from a form rather than from a provider.
func cleanCategories(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(in), MaxCategories))
	seen := make(map[string]bool, len(in))
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		if utf8.RuneCountInString(c) > MaxCategoryLen {
			c = string([]rune(c)[:MaxCategoryLen])
		}
		seen[c] = true
		if out = append(out, c); len(out) == MaxCategories {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
// status/notes apply only to a newly created entry.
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

	entry := &library.Entry{UserID: userID, BookID: b.ID, Status: req.Status, Notes: req.Notes}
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
//
// The books are fetched in one batch (book.Repository.GetByIDs), not one
// lookup per entry: every page that shows books goes through here, and a
// query per book is a round trip per book to Postgres — a few hundred of
// them, sequentially, before the page can render. Keep it batched.
func (s *Service) userRows(ctx context.Context, userID string) ([]libraryRow, error) {
	entries, err := s.library.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if _, dup := seen[e.BookID]; dup {
			continue
		}
		seen[e.BookID] = struct{}{}
		ids = append(ids, e.BookID)
	}

	books, err := s.books.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	out := make([]libraryRow, 0, len(entries))
	for _, e := range entries {
		b, ok := books[e.BookID]
		if !ok {
			s.log.Error("failed to resolve library entry's book", "entry_id", e.ID, "book_id", e.BookID)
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
	if !library.ValidStatus(o.Status) {
		o.Status = StatusAny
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
// separate, display-only filter and Status a filter on the user's own
// reading status (see ListOptions).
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
		if opts.Status != StatusAny && entryStatus(row.Entry) != opts.Status {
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
