package webapp

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/library"
	"github.com/larskristianhaga/hyllis.no/internal/quip"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
	"github.com/larskristianhaga/hyllis.no/internal/web"
)

// LookupAPI resolves an unknown ISBN via the hyllis lookup API
// (internal/apiserver). *api.Client implements it. It is the web app's only
// route to the external book providers; it saves nothing.
type LookupAPI interface {
	Lookup(ctx context.Context, isbn string) (*book.Book, error)
	// Cover fetches a book cover image from the provider hosting it, so
	// the browser never connects to one (see covers.go).
	Cover(ctx context.Context, rawURL string) (*api.Image, error)
	// Warm wakes the API (GET /health) without waiting on a lookup.
	Warm(ctx context.Context) error
}

// warmTimeout bounds the background wake-up call fired from the scan page.
// Fly normally starts a stopped machine in a second or two.
const warmTimeout = 10 * time.Second

// handlers wires the HTML routes to the template renderer, the user's
// bookshelf (Postgres, via shelf.Service), the lookup API and the Supabase
// Auth client.
type handlers struct {
	render *web.Renderer
	shelf  *shelf.Service
	lookup LookupAPI
	auth   *auth.Client
	log    *slog.Logger
	// admins is who may reach /admin; runner holds the one backfill run
	// the web app will do at a time (see admin.go).
	admins Admins
	runner *adminRunner
}

// sortFields orders the "this many rows gained this field" lines: the
// commonest first, then by name, so polling the page doesn't reshuffle
// them under the reader.
func sortFields(f []adminField) {
	slices.SortFunc(f, func(a, b adminField) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

// homeRecentLimit caps how many books the home page's "recently added"
// section shows.
const homeRecentLimit = 4

type homeData struct {
	Books []*cardView
	// Quip is the light-hearted one-liner at the top of the page, drawn
	// fresh on every visit from the clock, the calendar and the visitor's
	// own library. It is the zero Quip when there is nothing to say.
	Quip quip.Quip
	// Name is the visitor's display name, set only when they actually chose
	// one at signup — the profile's display name falls back to their email
	// when they didn't, and greeting someone by their own email isn't a
	// greeting.
	Name string
}

type searchResultsData struct {
	// Books is the current page of matches.
	Books  []*cardView
	Query  string
	Field  string
	Status string
	Sort   string
	// Total is the library's full, unfiltered size — shown alongside the
	// (possibly filtered) match count so "how many books do I have" always
	// reads correctly even while a search query narrows what's displayed.
	Total int
	// Matches is how many books matched the query/field filter across all
	// pages (== Total when nothing is filtered).
	Matches int
	// NextURL is the /books/search URL for the following page, or "" on the
	// last page. The book-cards partial renders an hx-trigger="revealed"
	// sentinel from it for infinite scroll.
	NextURL string
}

// Scan item states: one per outcome of a scan, rendered by the scan-item
// partial as one row of the /scan page's "Skannet nå" log.
const (
	scanAdded    = "added"     // saved to the library just now
	scanOwned    = "owned"     // the user already had it
	scanPreview  = "preview"   // found, waiting for "Legg til" (confirm mode)
	scanNotFound = "not_found" // every source missed: inline manual form
	scanError    = "error"     // invalid input or a failed lookup/save
	scanRemoved  = "removed"   // added, then undone from the scan log
)

// scanItemData backs the scan-item partial. Every scan endpoint answers
// with one, so each scan fills (and later updates) its own row in the log
// instead of replacing a shared result area the next scan would wipe.
type scanItemData struct {
	State string
	Book  *book.Book // nil for not_found/error
	ISBN  string
	// Message explains an error state.
	Message string
}

// entryDetailsData backs the entry-details partial: the per-user fields
// (reading status, notes) of one library entry.
type entryDetailsData struct {
	ID     string
	Status string
	Notes  string
	Saved  bool
	Error  string
}

type bookDetailData struct {
	Book    *book.Book
	Entry   *entryDetailsData
	Message string
}

// PageTitle gives the layout a per-page <title> (see web.Renderer).
func (d bookDetailData) PageTitle() string {
	if d.Book != nil {
		return d.Book.Title
	}
	return "Bok ikke funnet"
}

type importResultData struct {
	Added    int
	Existing int
	Skipped  int
}

type errorMessageData struct {
	Message string
}

func newHandlers(render *web.Renderer, shelfSvc *shelf.Service, lookupAPI LookupAPI, authClient *auth.Client, admins Admins, log *slog.Logger) *handlers {
	return &handlers{
		render: render, shelf: shelfSvc, lookup: lookupAPI, auth: authClient,
		admins: admins, log: log, runner: &adminRunner{},
	}
}

// userID is the logged-in user's id from their verified session. Every
// shelf call is scoped to it.
func userID(r *http.Request) string {
	claims, _ := auth.UserFromContext(r.Context())
	return claims.UserID()
}

// itemView returns a display copy of the item's book whose ID/CreatedAt are
// the library entry's, so book-card/book-detail templates' "/books/{{.ID}}"
// links and "Lagt til" date address this user's library entry rather than
// the (shared, cross-user) book row.
func itemView(it *shelf.Item) *book.Book {
	b := it.Book
	b.ID = it.ID
	b.CreatedAt = it.AddedAt
	return &b
}

// cardView is one library entry as the card templates see it: the shared
// book metadata (through the embedded *book.Book, so {{.Title}} and friends
// keep working) plus the per-user fields a card shows.
type cardView struct {
	*book.Book
	// Status is the normalized reading status, so a card can mark what the
	// owner is reading or has read.
	Status string
}

func itemViews(items []shelf.Item) []*book.Book {
	out := make([]*book.Book, 0, len(items))
	for i := range items {
		out = append(out, itemView(&items[i]))
	}
	return out
}

func itemCards(items []shelf.Item) []*cardView {
	out := make([]*cardView, 0, len(items))
	for i := range items {
		out = append(out, &cardView{Book: itemView(&items[i]), Status: items[i].Status})
	}
	return out
}

// --- full pages ------------------------------------------------------

// home renders the public landing page. When the visitor is logged in it
// also shows their own most-recently-added books; logged-out visitors see a
// generic landing view with no personal data.
func (h *handlers) home(w http.ResponseWriter, r *http.Request) {
	// Clock- and calendar-only facts: all a logged-out visitor gets, and
	// the fallback when we cannot read the library.
	facts := quip.Facts{Now: now()}

	if _, ok := auth.UserFromContext(r.Context()); !ok {
		h.render.Page(w, r, "home", homeData{Quip: quip.Pick(facts, nil)})
		return
	}

	data := homeData{Name: h.displayName(r)}
	snapshot, err := h.shelf.Snapshot(r.Context(), userID(r), homeRecentLimit, facts.Now)
	if err != nil {
		h.log.Error("home: library snapshot failed", "error", err)
	} else {
		data.Books = itemCards(snapshot.Recent)
		facts = quipFacts(facts.Now, snapshot.Stats)
	}
	data.Quip = quip.Pick(facts, nil)
	h.render.Page(w, r, "home", data)
}

// quipFacts maps a library snapshot onto the facts a front page greeting is
// built from. It is the only place the two vocabularies meet: internal/quip
// knows nothing about the bookshelf, and internal/shelf nothing about jokes.
func quipFacts(now time.Time, st shelf.Stats) quip.Facts {
	f := quip.Facts{
		Now:                now,
		LoggedIn:           true,
		Total:              st.Total,
		Unread:             st.Unread,
		Reading:            st.Reading,
		Read:               st.Read,
		Pages:              st.Pages,
		Authors:            st.Authors,
		TopAuthor:          st.TopAuthor,
		TopAuthorCount:     st.TopAuthorCount,
		OldestYear:         st.OldestYear,
		NewestYear:         st.NewestYear,
		AddedToday:         st.AddedToday,
		AddedThisWeek:      st.AddedThisWeek,
		NoCover:            st.NoCover,
		DaysSinceLastAdded: -1,
	}
	if !st.LastAdded.IsZero() {
		f.DaysSinceLastAdded = max(int(now.Sub(st.LastAdded).Hours()/24), 0)
	}
	return f
}

// displayName returns the visitor's chosen name, or "" both on lookup
// failure and when they never set one (see homeData.Name).
func (h *handlers) displayName(r *http.Request) string {
	p, err := h.shelf.Profile(r.Context(), userID(r))
	if err != nil || p.DisplayName == p.Email {
		return ""
	}
	return p.DisplayName
}

// notFoundData backs the not_found page.
type notFoundData struct {
	// Path is the address that matched nothing, echoed back so the reader
	// can see the typo.
	Path string
}

// notFound answers every unrouted path with the 404 page and a 404 status.
// It is reached through optionalAuth, so a logged-in visitor keeps their
// navigation instead of being shown the logged-out header.
func (h *handlers) notFound(w http.ResponseWriter, r *http.Request) {
	h.render.PageWithStatus(w, r, "not_found", http.StatusNotFound, notFoundData{Path: r.URL.Path})
}

func (h *handlers) scanPage(w http.ResponseWriter, r *http.Request) {
	h.warmLookup()
	h.render.Page(w, r, "scan", nil)
}

// warmLookup wakes the lookup API in the background when the scan page
// opens, so the first scanned ISBN does not wait for a stopped machine to
// start. The page never waits for it, and the call outlives the request.
// Failures are only logged: the lookup itself still works, just slower.
func (h *handlers) warmLookup() {
	if h.lookup == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), warmTimeout)
		defer cancel()
		if err := h.lookup.Warm(ctx); err != nil {
			h.log.Warn("scan: warming lookup API failed", "error", err)
		}
	}()
}

// libraryPage backs both GET /library and its alias GET /books. Optional
// "q"/"field"/"sort" query params filter the initial page load the same
// way /books/search does.
func (h *handlers) libraryPage(w http.ResponseWriter, r *http.Request) {
	q := parseLibraryQuery(r)
	data, err := h.searchData(r, q)
	if err != nil {
		h.log.Error("library: list failed", "error", err)
		h.render.Page(w, r, "library", searchResultsData{Field: q.Field, Status: q.Status, Sort: q.Sort})
		return
	}
	h.render.Page(w, r, "library", data)
}

// bookDetail takes a library entry id (not a books.id — the books table is
// shared across users, so "this user's copy" goes through their entry).
func (h *handlers) bookDetail(w http.ResponseWriter, r *http.Request) {
	it, err := h.shelf.Get(r.Context(), userID(r), r.PathValue("id"))
	if err != nil {
		if !errors.Is(err, shelf.ErrNotFound) {
			h.log.Error("book detail: get failed", "error", err)
		}
		h.render.PageWithStatus(w, r, "book_detail", http.StatusNotFound, bookDetailData{Message: "Boken ble ikke funnet."})
		return
	}
	h.render.Page(w, r, "book_detail", bookDetailData{Book: itemView(it), Entry: newEntryDetails(it)})
}

func newEntryDetails(it *shelf.Item) *entryDetailsData {
	status := it.Status
	if !library.ValidStatus(status) {
		status = library.StatusUnread
	}
	return &entryDetailsData{ID: it.ID, Status: status, Notes: it.Notes}
}

// entryUpdateErrors maps shelf validation errors to the messages shown on
// the entry-details form.
var entryUpdateErrors = map[error]string{
	shelf.ErrInvalidStatus: "Ugyldig lesestatus.",
	shelf.ErrNotesTooLong:  "Notatet er for langt (maks 2000 tegn).",
}

// bookUpdate backs PATCH /books/{id} (id is a library entry id): it saves
// the reading status and notes the user edited on the detail page and
// re-renders the entry-details form with a confirmation.
func (h *handlers) bookUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		h.render.Partial(w, "entry-details", &entryDetailsData{ID: id, Error: "Ugyldig forespørsel."})
		return
	}

	u := shelf.EntryUpdate{
		Status: r.FormValue("status"),
		Notes:  strings.TrimSpace(r.FormValue("notes")),
	}
	data := &entryDetailsData{ID: id, Status: u.Status, Notes: u.Notes}

	it, err := h.shelf.Update(r.Context(), userID(r), id, u)
	if err != nil {
		switch {
		case errors.Is(err, shelf.ErrNotFound):
			w.WriteHeader(http.StatusNotFound)
			return
		case entryUpdateErrors[err] != "":
			data.Error = entryUpdateErrors[err]
			if errors.Is(err, shelf.ErrInvalidStatus) {
				data.Status = library.StatusUnread
				if cur, err := h.shelf.Get(r.Context(), userID(r), id); err == nil {
					data.Status = newEntryDetails(cur).Status
				}
			}
		default:
			h.log.Error("failed to update library entry", "entry_id", id, "error", err)
			data.Error = "Kunne ikke lagre endringene. Prøv igjen."
		}
		h.render.Partial(w, "entry-details", data)
		return
	}

	data = newEntryDetails(it)
	data.Saved = true
	h.render.Partial(w, "entry-details", data)
}

func (h *handlers) loginPage(w http.ResponseWriter, r *http.Request) {
	h.render.Page(w, r, "login", errorMessageData{})
}

func (h *handlers) registerPage(w http.ResponseWriter, r *http.Request) {
	h.render.Page(w, r, "register", errorMessageData{})
}

// loginSubmit exchanges email/password for a Supabase session via
// auth.Client, sets the session cookies, and refreshes this user's local
// profile mirror before redirecting to /library.
func (h *handlers) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.render.Page(w, r, "login", errorMessageData{Message: "Ugyldig forespørsel."})
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")

	session, err := h.auth.SignInWithPassword(r.Context(), email, password)
	if err != nil {
		h.log.Info("login failed", "email", email, "error", err)
		h.render.Page(w, r, "login", errorMessageData{Message: "Feil e-post eller passord."})
		return
	}

	h.syncUserProfile(r, session)
	auth.SetSession(w, session.Tokens)
	http.Redirect(w, r, "/library", http.StatusSeeOther)
}

// registerSubmit signs up a new Supabase user. If the project requires
// email confirmation, Supabase issues no session yet — the user is told to
// check their email instead of being logged in immediately.
func (h *handlers) registerSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.render.Page(w, r, "register", errorMessageData{Message: "Ugyldig forespørsel."})
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	passwordConfirm := r.FormValue("password_confirm")

	if password != passwordConfirm {
		h.render.Page(w, r, "register", errorMessageData{Message: "Passordene er ikke like."})
		return
	}

	session, err := h.auth.SignUp(r.Context(), email, password, name)
	if err != nil {
		h.log.Info("registration failed", "email", email, "error", err)
		h.render.Page(w, r, "register", errorMessageData{Message: "Kunne ikke registrere kontoen. Prøv igjen."})
		return
	}

	if session.AccessToken == "" {
		h.render.Page(w, r, "login", errorMessageData{Message: "Sjekk e-posten din for å bekrefte kontoen før du logger inn."})
		return
	}

	h.syncUserProfile(r, session)
	auth.SetSession(w, session.Tokens)
	http.Redirect(w, r, "/library", http.StatusSeeOther)
}

// logoutSubmit clears the session cookies and best-effort revokes the
// session server-side. Revocation failure doesn't block logging the
// browser out locally.
func (h *handlers) logoutSubmit(w http.ResponseWriter, r *http.Request) {
	tokens := auth.ReadTokens(r)
	if tokens.AccessToken != "" {
		if err := h.auth.SignOut(r.Context(), tokens.AccessToken); err != nil {
			h.log.Info("sign out call to Supabase failed", "error", err)
		}
	}
	auth.ClearSession(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// syncUserProfile upserts the local profile mirror for a just-authenticated
// Supabase user. id/email come from the session Supabase just issued, never
// from the form. Failure is logged, not fatal: the user can still log in.
func (h *handlers) syncUserProfile(r *http.Request, s auth.Session) {
	if err := h.shelf.SyncProfile(r.Context(), s.User.ID, s.User.Email, s.User.DisplayName()); err != nil {
		h.log.Error("failed to sync user profile", "error", err)
	}
}

// --- HTMX partial endpoints -------------------------------------------

// scanSubmit backs both the camera scanner and the typed-ISBN field on the
// /scan page (both via htmx.ajax from scanner.js). It resolves the ISBN via
// the lookup API (cache → external providers) and answers with one
// scan-item row. If the "auto" form value is "true" (the page's default
// "Legg til automatisk" mode) the book is saved at once; otherwise the row
// is a preview with a "Legg til" button (see confirmSubmit). When nothing
// resolves the ISBN the row carries an inline manual form (manualSubmit).
func (h *handlers) scanSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.scanError(w, "", "Ugyldig forespørsel.")
		return
	}

	isbn := strings.TrimSpace(r.FormValue("isbn"))

	switch r.FormValue("source") {
	case "camera":
		h.log.Info("scan: isbn detected by camera", "isbn", isbn)
	default:
		h.log.Info("scan: isbn typed manually and submitted", "isbn", isbn)
	}

	if !book.ValidEAN13(isbn) {
		h.scanError(w, isbn, "Ugyldig ISBN/EAN-13-kode. Koden må bestå av 13 siffer.")
		return
	}

	// Already in this user's library: say so, without spending a lookup on
	// a book we already know in full. If the shared row still lacks
	// something (a cover, say, or it was typed in by hand), scanning it
	// again is a chance to fill the gap for everyone who owns it. Any error
	// counts as "not owned" — the save path handles duplicates too.
	if owned, err := h.shelf.GetByISBN(r.Context(), userID(r), isbn); err == nil {
		if owned.Book.Incomplete() {
			if found, err := h.lookup.Lookup(r.Context(), isbn); err == nil {
				if enriched := h.enrich(r, found); enriched != nil {
					owned.Book = *enriched
				}
			} else if !api.IsCode(err, api.CodeNotFound) {
				h.log.Warn("scan: re-lookup of owned book failed", "isbn", isbn, "error", err)
			}
		}
		h.render.Partial(w, "scan-item", scanItemData{State: scanOwned, Book: itemView(owned), ISBN: isbn})
		return
	}

	b, err := h.lookup.Lookup(r.Context(), isbn)
	if api.IsCode(err, api.CodeNotFound) {
		h.render.Partial(w, "scan-item", scanItemData{State: scanNotFound, ISBN: isbn})
		return
	}
	if err != nil {
		h.log.Error("scan: lookup failed", "isbn", isbn, "error", err)
		h.scanError(w, isbn, "Oppslaget feilet. Prøv igjen.")
		return
	}

	// Someone else may already have this ISBN on their shelf: let this
	// lookup fill whatever the shared row lacks, and show (and save) the
	// merged book, which may also have fields today's lookup didn't.
	if enriched := h.enrich(r, b); enriched != nil {
		b = enriched
	}

	if r.FormValue("auto") == "true" {
		h.addAndRender(w, r, shelf.AddRequest{Book: *b}, "Fant boken, men kunne ikke lagre den. Prøv igjen.")
		return
	}

	h.render.Partial(w, "scan-item", scanItemData{State: scanPreview, Book: b, ISBN: isbn})
}

// enrich merges a book the lookup API just resolved into the shared books
// row for its ISBN (shelf.Service.Enrich), so scans help each other. It
// returns the stored, merged book, or nil when no one has the ISBN yet or
// enriching failed (only logged: the scan itself still works). Only ever
// called with lookup results — never with form or CSV data, which users
// control.
func (h *handlers) enrich(r *http.Request, found *book.Book) *book.Book {
	stored, err := h.shelf.Enrich(r.Context(), *found)
	if err != nil {
		if !errors.Is(err, shelf.ErrNotFound) {
			h.log.Warn("scan: enriching shared book failed", "isbn", found.ISBN, "error", err)
		}
		return nil
	}
	b := *stored
	b.ID, b.CreatedAt = "", time.Time{}
	return &b
}

// confirmSubmit backs the "Legg til" button on a preview row. It re-reads
// the resolved book's fields from the form (round-tripped as hidden inputs,
// since the book was never persisted after scanSubmit's lookup) and only
// now adds it.
func (h *handlers) confirmSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.scanError(w, "", "Ugyldig forespørsel.")
		return
	}

	isbn := strings.TrimSpace(r.FormValue("isbn"))
	title := strings.TrimSpace(r.FormValue("title"))
	author := strings.TrimSpace(r.FormValue("author"))

	if !book.ValidEAN13(isbn) || title == "" || author == "" {
		h.scanError(w, isbn, "Ugyldig bokdata. Prøv å skanne igjen.")
		return
	}

	source := r.FormValue("source")
	if source == "" {
		source = "manual"
	}

	year, _ := strconv.Atoi(r.FormValue("year"))
	pages, _ := strconv.Atoi(r.FormValue("pages"))

	b := book.Book{
		ISBN:      isbn,
		Title:     title,
		Author:    author,
		Publisher: strings.TrimSpace(r.FormValue("publisher")),
		Year:      year,
		CoverURL:  strings.TrimSpace(r.FormValue("cover_url")),
		// The lookup's own shelf fields, carried through the preview so
		// confirming a scan doesn't throw away what it found.
		Format:       strings.TrimSpace(r.FormValue("format")),
		BackCoverURL: strings.TrimSpace(r.FormValue("back_cover_url")),
		Categories:   r.Form["categories"],
		// Colours are checked against palette.Valid in shelf.validateAdd:
		// they left us as hex, but they come back as form input.
		CoverColors:     r.Form["cover_colors"],
		BackCoverColors: r.Form["back_cover_colors"],
		Language:        strings.TrimSpace(r.FormValue("language")),
		Pages:           pages,
		Source:          source,
	}
	h.addAndRender(w, r, shelf.AddRequest{Book: b}, "Fant boken, men kunne ikke lagre den. Prøv igjen.")
}

// manualSubmit backs the inline form on a not_found row, shown when every
// lookup source missed. The book is persisted with kilde "manual". Missing
// fields re-render the form (with what was typed) instead of an error row,
// so nothing the user typed is lost.
func (h *handlers) manualSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.scanError(w, "", "Ugyldig forespørsel.")
		return
	}

	isbn := strings.TrimSpace(r.FormValue("isbn"))
	title := strings.TrimSpace(r.FormValue("title"))
	author := strings.TrimSpace(r.FormValue("author"))
	publisher := strings.TrimSpace(r.FormValue("publisher"))

	if !book.ValidEAN13(isbn) {
		h.scanError(w, isbn, "Ugyldig ISBN/EAN-13-kode. Koden må bestå av 13 siffer.")
		return
	}
	b := book.Book{ISBN: isbn, Title: title, Author: author, Publisher: publisher, Source: "manual"}
	if title == "" || author == "" {
		h.render.Partial(w, "scan-item", scanItemData{
			State: scanNotFound, ISBN: isbn, Book: &b,
			Message: "Fyll inn tittel og forfatter.",
		})
		return
	}

	h.addAndRender(w, r, shelf.AddRequest{Book: b}, "Kunne ikke lagre boken. Prøv igjen.")
}

// addAndRender adds req to the user's shelf and renders the resulting
// scan-item row (added, or owned when it was already there).
func (h *handlers) addAndRender(w http.ResponseWriter, r *http.Request, req shelf.AddRequest, failMsg string) {
	res, err := h.shelf.Add(r.Context(), userID(r), req)
	if err != nil {
		h.log.Error("add book failed", "isbn", req.Book.ISBN, "error", err)
		h.scanError(w, req.Book.ISBN, failMsg)
		return
	}
	state := scanAdded
	if res.Existed {
		state = scanOwned
	}
	h.render.Partial(w, "scan-item", scanItemData{State: state, Book: itemView(&res.Item), ISBN: req.Book.ISBN})
}

// scanError renders an error row. It is still a 200, so htmx swaps it into
// the scan log; the row offers to retry the ISBN.
func (h *handlers) scanError(w http.ResponseWriter, isbn, msg string) {
	h.render.Partial(w, "scan-item", scanItemData{State: scanError, ISBN: isbn, Message: msg})
}

// defaultSearchField is used when the "field" query param is missing or
// unrecognized. It shows every book that matched the search query.
const defaultSearchField = shelf.FieldAll

// libraryQuery is the parsed, normalized "q"/"field"/"sort"/"page" query
// of /library, /books and /books/search.
type libraryQuery struct {
	Q      string
	Field  string
	Status string
	Sort   string
	Page   int
}

func parseLibraryQuery(r *http.Request) libraryQuery {
	v := r.URL.Query()
	q := libraryQuery{
		Q:      strings.TrimSpace(v.Get("q")),
		Field:  v.Get("field"),
		Status: v.Get("status"),
		Sort:   v.Get("sort"),
		Page:   1,
	}
	if q.Field == "" {
		q.Field = defaultSearchField
	}
	if !library.ValidStatus(q.Status) {
		q.Status = shelf.StatusAny
	}
	switch q.Sort {
	case shelf.SortNewest, shelf.SortOldest, shelf.SortTitle, shelf.SortAuthor:
	default:
		q.Sort = shelf.SortNewest
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 1 {
		q.Page = min(n, 10000)
	}
	return q
}

// pageURL returns the /books/search URL for page n of q.
func (q libraryQuery) pageURL(n int) string {
	v := url.Values{}
	v.Set("q", q.Q)
	v.Set("field", q.Field)
	v.Set("status", q.Status)
	v.Set("sort", q.Sort)
	v.Set("page", strconv.Itoa(n))
	return "/books/search?" + v.Encode()
}

// librarySearch backs the search-as-you-type input on the library page.
// Page 1 renders the stats line plus the first grid page; later pages
// (infinite scroll) render only the next batch of cards.
func (h *handlers) librarySearch(w http.ResponseWriter, r *http.Request) {
	q := parseLibraryQuery(r)

	data, err := h.searchData(r, q)
	if err != nil {
		h.log.Error("library search failed", "error", err)
		h.render.Partial(w, "search-results", searchResultsData{Query: q.Q, Field: q.Field, Status: q.Status, Sort: q.Sort})
		return
	}

	if q.Page > 1 {
		h.render.Partial(w, "book-cards", data)
		return
	}
	h.render.Partial(w, "search-results", data)
}

// searchData fetches one page of the caller's library — search is local to
// Postgres, never an external lookup.
func (h *handlers) searchData(r *http.Request, q libraryQuery) (searchResultsData, error) {
	page, err := h.shelf.List(r.Context(), userID(r), shelf.ListOptions{
		Q: q.Q, Field: q.Field, Status: q.Status, Sort: q.Sort, Page: q.Page,
	})
	if err != nil {
		return searchResultsData{}, err
	}
	data := searchResultsData{
		Books:   itemCards(page.Items),
		Query:   q.Q,
		Field:   q.Field,
		Status:  q.Status,
		Sort:    q.Sort,
		Total:   page.Total,
		Matches: page.Matches,
	}
	if page.NextPage > 0 {
		data.NextURL = q.pageURL(page.NextPage)
	}
	return data, nil
}

// bookDelete backs DELETE /books/{id}, where id is a library entry id: 204
// on success, 404 if the entry doesn't exist or doesn't belong to the
// caller, 500 otherwise. For htmx requests an HX-Redirect back to /library
// is set so the client navigates away from the deleted book's page.
func (h *handlers) bookDelete(w http.ResponseWriter, r *http.Request) {
	// "Angre" on a scan log row: answer with the row's removed state instead
	// of redirecting away from the scanner.
	fromScan := r.URL.Query().Get("from") == "scan"
	var removed *book.Book
	if fromScan {
		if it, err := h.shelf.Get(r.Context(), userID(r), r.PathValue("id")); err == nil {
			removed = itemView(it)
		}
	}

	if err := h.shelf.Delete(r.Context(), userID(r), r.PathValue("id")); err != nil {
		if errors.Is(err, shelf.ErrNotFound) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h.log.Error("delete entry failed", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if fromScan && removed != nil {
		h.render.Partial(w, "scan-item", scanItemData{State: scanRemoved, Book: removed, ISBN: removed.ISBN})
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/library")
	}
	w.WriteHeader(http.StatusNoContent)
}
