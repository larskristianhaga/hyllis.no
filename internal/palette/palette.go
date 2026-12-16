// Package palette picks out the few colours an image is mostly made of.
//
// It exists so a bookshelf can be arranged by how the books actually look
// rather than by author or title. What it does NOT do is tell you the
// colour of a book's spine: a spine is very often white, black or the
// publisher's own colour however loud the front is, and no provider gives
// us a picture of one to check against. These are the colours of the
// pictures we have — the front and the back — and that is all they should
// ever be presented as.
//
// The order is how much of the picture each colour covers, and that is
// not the same as how much of it you notice. A children's book whose
// front is covered in small orange leaves against a large grey street
// comes back grey first and orange fifth: the greys are fewer, larger,
// more even areas, while the leaves are scattered over a dozen nearby
// shades. Both colours are in the list, so weighting a vivid colour above
// a dull one is possible — but that is a judgement about how a shelf
// should look, so it belongs where shelves are arranged, not here. Do not
// read the first entry as "the colour of the book".
//
// It depends on nothing outside the standard library, knows nothing about
// books, and does no I/O: give it an image, get hex strings back.
package palette

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"slices"
)

const (
	// MaxColors is the most colours Dominant will return.
	MaxColors = 5

	// maxSamples bounds how many pixels are looked at. A cover is a few
	// hundred thousand pixels and the answer stops moving long before
	// that, so sampling keeps a lookup's cost flat whatever size the
	// provider happens to serve.
	maxSamples = 20000

	// levels is how many steps each of red, green and blue is divided
	// into when grouping pixels, so 8*8*8 = 512 groups. The group only
	// decides which pixels count as "the same colour"; the colour that
	// comes back is the average of the pixels in it, so the coarse grid
	// costs no accuracy.
	levels = 8

	// mergeDistance is how close two of those averages have to be, as a
	// plain RGB distance, before they are treated as one colour. Without
	// it a dark cover comes back as five near-identical blacks, which
	// says far less than one black and whatever else is there. The
	// largest possible distance is about 441.
	mergeDistance = 40

	// opaqueEnough skips pixels that are more transparent than this, so a
	// PNG's see-through border doesn't vote.
	opaqueEnough = 0x8000
)

// swatch is one candidate colour: the average of the pixels grouped into
// a cell of the colour grid, and how many there were.
type swatch struct {
	r, g, b float64
	n       int
	first   int
}

// bucket accumulates the pixels grouped into one cell of the colour grid.
type bucket struct {
	n          int
	rSum       uint64
	gSum       uint64
	bSum       uint64
	firstIndex int // keeps the result stable for buckets of equal size
}

// Dominant returns the colours img is mostly made of as "#rrggbb" strings,
// the most of it first, at most MaxColors of them. It returns nil for a nil
// or empty image, or one with nothing opaque in it.
//
// The order is deterministic: equally common colours come back in a fixed
// order rather than whatever the map happened to do.
func Dominant(img image.Image) []string {
	if img == nil {
		return nil
	}
	bounds := img.Bounds()
	if bounds.Empty() {
		return nil
	}

	step := sampleStep(bounds.Dx(), bounds.Dy())
	buckets := make(map[int]*bucket)
	seen := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y += step {
		for x := bounds.Min.X; x < bounds.Max.X; x += step {
			r16, g16, b16, a16 := img.At(x, y).RGBA()
			if a16 < opaqueEnough {
				continue
			}
			r, g, b := r16>>8, g16>>8, b16>>8
			key := cell(r)*levels*levels + cell(g)*levels + cell(b)
			bk := buckets[key]
			if bk == nil {
				bk = &bucket{firstIndex: seen}
				buckets[key] = bk
			}
			bk.n++
			bk.rSum += uint64(r)
			bk.gSum += uint64(g)
			bk.bSum += uint64(b)
			seen++
		}
	}
	if len(buckets) == 0 {
		return nil
	}

	all := make([]swatch, 0, len(buckets))
	for _, bk := range buckets {
		all = append(all, swatch{
			r:     float64(bk.rSum) / float64(bk.n),
			g:     float64(bk.gSum) / float64(bk.n),
			b:     float64(bk.bSum) / float64(bk.n),
			n:     bk.n,
			first: bk.firstIndex,
		})
	}
	// Commonest first; ties broken by where the colour was first seen, so
	// two runs over the same image always agree.
	slices.SortFunc(all, func(x, y swatch) int {
		if c := cmp.Compare(y.n, x.n); c != 0 {
			return c
		}
		return cmp.Compare(x.first, y.first)
	})

	out := make([]string, 0, MaxColors)
	kept := make([]swatch, 0, MaxColors)
	for _, s := range all {
		if len(out) == MaxColors {
			break
		}
		if slices.ContainsFunc(kept, func(k swatch) bool { return near(k, s) }) {
			continue
		}
		kept = append(kept, s)
		out = append(out, hex(s.r, s.g, s.b))
	}
	return out
}

// near reports whether two averaged colours are close enough to count as
// the same one.
func near(a, b swatch) bool {
	dr, dg, db := a.r-b.r, a.g-b.g, a.b-b.b
	return math.Sqrt(dr*dr+dg*dg+db*db) < mergeDistance
}

// sampleStep is how many pixels to skip in each direction to look at about
// maxSamples of them. It is never below 1.
func sampleStep(w, h int) int {
	total := w * h
	if total <= maxSamples {
		return 1
	}
	return int(math.Sqrt(float64(total)/float64(maxSamples))) + 1
}

// cell maps one 0-255 channel onto the colour grid.
func cell(v uint32) int {
	c := int(v) * levels / 256
	if c >= levels {
		c = levels - 1
	}
	return c
}

// hex renders an averaged colour as "#rrggbb".
func hex(r, g, b float64) string {
	return fmt.Sprintf("#%02x%02x%02x", round(r), round(g), round(b))
}

func round(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// Valid reports whether s is a colour as Dominant writes them: a "#" and
// six lower-case hex digits. Anything stored or accepted from a form is
// checked with this, because a colour that came back through a form is
// user input like any other.
func Valid(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for i := 1; i < 7; i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
