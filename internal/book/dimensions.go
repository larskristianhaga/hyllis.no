package book

// Physical spine geometry, used to draw a book on a shelf (see the /shelves
// page). These are estimates, not measurements: no provider we query today
// returns real dimensions, so the numbers come from what we do know.
//
// Thickness is honest — it follows from the page count, which most sources
// give us. Height is not: telling a pocket from a hardback needs the binding
// format, and nothing in book.Book carries it yet, so every book currently
// reports the same height. ARK's product search does return it (a "formats"
// field holding "Pocket", "Heftet" or "Innbundet"), so this is where that
// lands once the provider parses it, and the shelf silhouette starts varying
// for real. Until then, don't invent variation here: a made-up height would
// draw a shelf that doesn't match the one in the room.
const (
	// DefaultHeightMM is the height used for every book until the binding
	// format is known — roughly a Norwegian trade paperback.
	DefaultHeightMM = 210

	// MinSpineMM and MaxSpineMM clamp the estimate, so a missing or absurd
	// page count can't draw a hairline or a brick.
	MinSpineMM = 8
	MaxSpineMM = 70

	// DefaultSpineMM is the thickness assumed when the page count is
	// unknown: a middling paperback.
	DefaultSpineMM = 20

	// mmPerPage is the thickness one page adds. Two pages share a sheet of
	// roughly 0.11 mm book paper, so a page is about half that.
	mmPerPage = 0.055

	// coverMM is what the covers and glue add on top of the paper block.
	coverMM = 3.0
)

// HeightMM is how tall the book stands on a shelf, in millimetres.
func (b Book) HeightMM() int {
	return DefaultHeightMM
}

// SpineMM is how much shelf width the book takes up, in millimetres,
// estimated from its page count and clamped to a believable range.
func (b Book) SpineMM() int {
	if b.Pages <= 0 {
		return DefaultSpineMM
	}
	mm := int(float64(b.Pages)*mmPerPage + coverMM + 0.5)
	return min(max(mm, MinSpineMM), MaxSpineMM)
}
