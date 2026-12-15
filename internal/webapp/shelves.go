package webapp

import (
	"errors"
	"net/http"
	"strings"

	"github.com/larskristianhaga/hyllis.no/internal/book"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
)

// The shelves page draws each shelf as an SVG, one rectangle per spine, in
// millimetres: book.Book's HeightMM/SpineMM are the user units, so there is
// no scaling arithmetic here and the drawing stays true to the real widths.
// The viewBox makes the browser fit it to the column.
const (
	// shelfPadMM is the gap between the end of the row of books and the
	// edge of the drawing.
	shelfPadMM = 10
	// shelfFloorMM is how thick the shelf board under the books is drawn.
	shelfFloorMM = 8
	// shelfMinSpineLabelMM is the narrowest spine that still gets its title
	// printed along it; thinner ones would just show clipped letters.
	shelfMinSpineLabelMM = 13
	// spineLabelInsetMM is how far down from the top of the spine the
	// rotated title starts.
	spineLabelInsetMM = 8
	// shelfMaxLabelRunes truncates a spine label to what fits down a
	// 210 mm-tall spine at the font size styles.css uses.
	shelfMaxLabelRunes = 30
)

// spineView is one book drawn standing on a shelf. X/Y/W/H are in the
// SVG's millimetre user units, with Y measured from the top of the drawing
// so the books sit on the floor regardless of their height.
type spineView struct {
	EntryID string
	Title   string
	Author  string
	Format  string
	Label   string
	X       int
	Y       int
	W       int
	H       int
	// Last marks the rightmost book, whose "flytt høyre" button is
	// disabled (as First does on the left).
	First bool
	Last  bool
	// LabelX/LabelY are where the rotated title starts, so the template
	// needs no arithmetic of its own.
	LabelX int
	LabelY int
}

// shelfView is one shelf: the drawing plus the data its controls need.
type shelfView struct {
	ID     string
	Name   string
	Spines []spineView
	// Width and Height are the SVG viewBox dimensions, in millimetres.
	Width  int
	Height int
	Count  int
	// FloorY is the top of the shelf board the books stand on.
	FloorY int
	FloorH int
	// SpineSumMM is the total width of the books on the shelf, the one
	// honest answer to "how full is it" — the app never asks how long the
	// shelf actually is.
	SpineSumMM int
}

// shelvesData backs the shelves page and the shelves-board partial. Every
// mutation re-renders the whole board, so the page can't drift out of sync
// with the database after a move.
type shelvesData struct {
	Shelves []shelfView
	// Unplaced are the books the user owns but hasn't put on a shelf.
	Unplaced []*book.Book
	Error    string
}

// PageTitle gives the layout a per-page <title> (see web.Renderer).
func (d shelvesData) PageTitle() string { return "Bokhyller" }

// shelfErrors maps shelf validation errors to the messages shown on the
// page.
var shelfErrors = map[error]string{
	shelf.ErrShelfNameRequired: "Hylla må ha et navn.",
	shelf.ErrShelfNameTooLong:  "Navnet er for langt (maks 60 tegn).",
	shelf.ErrDuplicateShelf:    "Du har allerede en hylle med det navnet.",
	shelf.ErrTooManyShelves:    "Du har nådd grensen på 200 hyller.",
	shelf.ErrNotOnShelf:        "Boka står ikke i en hylle.",
}

// shelvesPage renders GET /shelves.
func (h *handlers) shelvesPage(w http.ResponseWriter, r *http.Request) {
	data, err := h.boardData(r)
	if err != nil {
		h.log.Error("shelves: list failed", "error", err)
		h.render.Page(w, r, "shelves", shelvesData{Error: "Kunne ikke hente hyllene dine. Prøv igjen."})
		return
	}
	h.render.Page(w, r, "shelves", data)
}

// shelfCreate backs POST /shelves.
func (h *handlers) shelfCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderBoard(w, r, "Ugyldig forespørsel.")
		return
	}
	_, err := h.shelf.CreateShelf(r.Context(), userID(r), r.FormValue("name"))
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke lage hylla. Prøv igjen."))
}

// shelfRename backs PATCH /shelves/{id}.
func (h *handlers) shelfRename(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderBoard(w, r, "Ugyldig forespørsel.")
		return
	}
	_, err := h.shelf.RenameShelf(r.Context(), userID(r), r.PathValue("id"), r.FormValue("name"))
	if errors.Is(err, shelf.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke endre navnet. Prøv igjen."))
}

// shelfDelete backs DELETE /shelves/{id}. The books on the shelf stay in
// the library and become unplaced.
func (h *handlers) shelfDelete(w http.ResponseWriter, r *http.Request) {
	err := h.shelf.DeleteShelf(r.Context(), userID(r), r.PathValue("id"))
	if errors.Is(err, shelf.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke slette hylla. Prøv igjen."))
}

// shelfPlace backs POST /shelves/{id}/books: it puts the chosen library
// entry at the right-hand end of the shelf.
func (h *handlers) shelfPlace(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderBoard(w, r, "Ugyldig forespørsel.")
		return
	}
	entryID := strings.TrimSpace(r.FormValue("entry_id"))
	if entryID == "" {
		h.renderBoard(w, r, "Velg en bok å sette i hylla.")
		return
	}
	err := h.shelf.Place(r.Context(), userID(r), r.PathValue("id"), entryID)
	if errors.Is(err, shelf.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke sette boka i hylla. Prøv igjen."))
}

// shelfRemove backs DELETE /shelves/{id}/books/{entryId}: it takes the book
// off the shelf without touching the user's library.
func (h *handlers) shelfRemove(w http.ResponseWriter, r *http.Request) {
	err := h.shelf.Place(r.Context(), userID(r), "", r.PathValue("entryId"))
	if errors.Is(err, shelf.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke ta boka ut av hylla. Prøv igjen."))
}

// shelfMove backs POST /shelves/{id}/books/{entryId}/move: one step left or
// right along the shelf. Anything other than dir=left means right.
func (h *handlers) shelfMove(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderBoard(w, r, "Ugyldig forespørsel.")
		return
	}
	delta := 1
	if r.FormValue("dir") == "left" {
		delta = -1
	}
	err := h.shelf.Shift(r.Context(), userID(r), r.PathValue("entryId"), delta)
	if errors.Is(err, shelf.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h.renderBoard(w, r, h.shelfErrorMessage(err, "Kunne ikke flytte boka. Prøv igjen."))
}

// shelfErrorMessage turns a shelf error into the message to show, logging
// anything that isn't a known validation error. It returns "" on success.
func (h *handlers) shelfErrorMessage(err error, fallback string) string {
	switch {
	case err == nil:
		return ""
	case shelfErrors[err] != "":
		return shelfErrors[err]
	default:
		h.log.Error("shelves: operation failed", "error", err)
		return fallback
	}
}

// renderBoard re-reads the board and renders the shelves-board partial,
// optionally with an error message above it.
func (h *handlers) renderBoard(w http.ResponseWriter, r *http.Request, message string) {
	data, err := h.boardData(r)
	if err != nil {
		h.log.Error("shelves: list failed", "error", err)
		h.render.Partial(w, "shelves-board", shelvesData{Error: "Kunne ikke hente hyllene dine. Prøv igjen."})
		return
	}
	data.Error = message
	h.render.Partial(w, "shelves-board", data)
}

// boardData loads the user's shelves and lays each one out for drawing.
func (h *handlers) boardData(r *http.Request) (shelvesData, error) {
	board, err := h.shelf.Shelves(r.Context(), userID(r))
	if err != nil {
		return shelvesData{}, err
	}

	data := shelvesData{
		Shelves:  make([]shelfView, 0, len(board.Shelves)),
		Unplaced: itemViews(board.Unplaced),
	}
	// Every shelf is drawn to the same height, so that one vertical scale
	// covers the page: the SVGs are all rendered at the same CSS height,
	// so a shelf of nothing but pockets must not stretch them to look as
	// tall as the hardbacks on the shelf below. The tallest book anywhere
	// sets it, and the default keeps a short shelf from being blown up.
	tallest := book.DefaultHeightMM
	for _, sh := range board.Shelves {
		for i := range sh.Items {
			tallest = max(tallest, sh.Items[i].Book.HeightMM())
		}
	}
	for i := range board.Shelves {
		data.Shelves = append(data.Shelves, layOutShelf(&board.Shelves[i], tallest))
	}
	return data, nil
}

// layOutShelf turns one shelf's books into spine rectangles, placed side by
// side from the left and standing on a common floor. tallestMM is the
// drawing height shared by every shelf on the page, in millimetres, not
// counting the shelf board itself.
func layOutShelf(sh *shelf.ShelfView, tallestMM int) shelfView {
	out := shelfView{
		ID:     sh.ID,
		Name:   sh.Name,
		Count:  len(sh.Items),
		Height: tallestMM + shelfFloorMM,
		FloorH: shelfFloorMM,
	}
	out.FloorY = out.Height - shelfFloorMM

	x := shelfPadMM
	for i := range sh.Items {
		it := &sh.Items[i]
		w, hgt := it.Book.SpineMM(), it.Book.HeightMM()
		top := out.FloorY - hgt
		out.Spines = append(out.Spines, spineView{
			EntryID: it.ID,
			Title:   it.Book.Title,
			Author:  it.Book.Author,
			Format:  it.Book.Format,
			Label:   spineLabel(it.Book.Title, w),
			X:       x,
			Y:       top,
			W:       w,
			H:       hgt,
			First:   i == 0,
			Last:    i == len(sh.Items)-1,
			LabelX:  x + w/2,
			LabelY:  top + spineLabelInsetMM,
		})
		x += w
		out.SpineSumMM += w
	}
	out.Width = x + shelfPadMM
	return out
}

// spineLabel is the title as printed down the spine: empty when the spine
// is too narrow to read, and truncated when the title is longer than the
// book is tall.
func spineLabel(title string, spineMM int) string {
	if spineMM < shelfMinSpineLabelMM {
		return ""
	}
	r := []rune(strings.TrimSpace(title))
	if len(r) <= shelfMaxLabelRunes {
		return string(r)
	}
	return strings.TrimRight(string(r[:shelfMaxLabelRunes-1]), " ") + "…"
}
