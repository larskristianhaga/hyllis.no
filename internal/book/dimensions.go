package book

// Physical spine geometry, used to draw a book on a shelf (see the
// /shelves page). These are estimates, not measurements: no provider we
// query returns a book's real dimensions.
//
// Thickness follows from the page count, which most sources give us.
// Height follows from the binding, which only the Norwegian booksellers
// report (ARK's product search has it; see internal/lookup/ark.go). A book
// whose binding nobody told us about falls back to one middling height —
// better a flat stretch of shelf than invented variation that doesn't
// match the room.
const (
	// DefaultHeightMM is the height used when the binding is unknown:
	// roughly a Norwegian trade paperback.
	DefaultHeightMM = 210

	// MinSpineMM and MaxSpineMM clamp the thickness estimate, so a missing
	// or absurd page count can't draw a hairline or a brick.
	MinSpineMM = 8
	MaxSpineMM = 70

	// DefaultSpineMM is the thickness assumed when the page count is
	// unknown: a middling paperback.
	DefaultSpineMM = 20

	// mmPerPage is the thickness one page adds. Two pages share a sheet of
	// roughly 0.11 mm book paper, so a page is about half that.
	mmPerPage = 0.055

	// coverMM is what a soft cover and the glue add on top of the paper
	// block; boardCoverMM is the same for the stiff boards of a hardback.
	coverMM      = 3.0
	boardCoverMM = 6.0
)

// formatHeightMM is the shelf height of each binding, in millimetres.
// Norwegian pocket editions are about 11×18 cm, trade paperbacks about
// 13.5×21, hardbacks about 15×23.
var formatHeightMM = map[string]int{
	FormatPocket:     180,
	FormatHeftet:     205,
	FormatSpiral:     210,
	FormatFleksibind: 215,
	FormatKartonert:  220,
	FormatInnbundet:  230,
}

// HeightMM is how tall the book stands on a shelf, in millimetres.
func (b Book) HeightMM() int {
	if h, ok := formatHeightMM[b.Format]; ok {
		return h
	}
	return DefaultHeightMM
}

// SpineMM is how much shelf width the book takes up, in millimetres,
// estimated from its page count and binding, and clamped to a believable
// range.
func (b Book) SpineMM() int {
	if b.Pages <= 0 {
		return DefaultSpineMM
	}
	cover := coverMM
	if b.Format == FormatInnbundet || b.Format == FormatKartonert {
		cover = boardCoverMM
	}
	mm := int(float64(b.Pages)*mmPerPage + cover + 0.5)
	return min(max(mm, MinSpineMM), MaxSpineMM)
}
