package palette

import (
	"image"
	"image/color"
	"slices"
	"testing"
)

// fill paints the whole of img one colour.
func fill(img *image.RGBA, c color.RGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

// band paints rows [y0,y1) one colour, the way a cover has a block of
// background and a block of title bar.
func band(img *image.RGBA, y0, y1 int, c color.RGBA) {
	b := img.Bounds()
	for y := y0; y < y1; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func TestDominantOfASingleColourIsThatColour(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 60, 90))
	fill(img, color.RGBA{R: 0x2e, G: 0x6f, B: 0x40, A: 0xff})

	got := Dominant(img)
	if len(got) != 1 {
		t.Fatalf("Dominant = %v, want exactly one colour", got)
	}
	if got[0] != "#2e6f40" {
		t.Errorf("Dominant = %v, want #2e6f40", got)
	}
}

func TestDominantOrdersByHowMuchOfTheImageIsThatColour(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	fill(img, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}) // 70 rows white
	band(img, 70, 95, color.RGBA{R: 0xc0, G: 0x20, B: 0x20, A: 0xff})
	band(img, 95, 100, color.RGBA{R: 0x10, G: 0x10, B: 0x80, A: 0xff})

	got := Dominant(img)
	want := []string{"#ffffff", "#c02020", "#101080"}
	if !slices.Equal(got, want) {
		t.Errorf("Dominant = %v, want %v", got, want)
	}
}

func TestDominantMergesNearlyIdenticalShades(t *testing.T) {
	// Four barely-different darks and one clear red. Reporting five
	// colours here would say much less than reporting two.
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	band(img, 0, 20, color.RGBA{R: 0x10, G: 0x10, B: 0x12, A: 0xff})
	band(img, 20, 40, color.RGBA{R: 0x12, G: 0x11, B: 0x10, A: 0xff})
	band(img, 40, 60, color.RGBA{R: 0x0e, G: 0x13, B: 0x11, A: 0xff})
	band(img, 60, 80, color.RGBA{R: 0x11, G: 0x0f, B: 0x14, A: 0xff})
	band(img, 80, 100, color.RGBA{R: 0xd0, G: 0x20, B: 0x20, A: 0xff})

	got := Dominant(img)
	if len(got) != 2 {
		t.Fatalf("Dominant = %v, want the darks merged into one plus the red", got)
	}
	if got[1] != "#d02020" {
		t.Errorf("Dominant = %v, want the red kept as the second colour", got)
	}
}

func TestDominantReturnsAtMostMaxColors(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	shades := []color.RGBA{
		{R: 0xff, A: 0xff}, {G: 0xff, A: 0xff}, {B: 0xff, A: 0xff},
		{R: 0xff, G: 0xff, A: 0xff}, {R: 0xff, B: 0xff, A: 0xff},
		{G: 0xff, B: 0xff, A: 0xff}, {R: 0xff, G: 0xff, B: 0xff, A: 0xff},
	}
	for i, c := range shades {
		band(img, i*14, min((i+1)*14, 100), c)
	}

	got := Dominant(img)
	if len(got) > MaxColors {
		t.Errorf("Dominant returned %d colours (%v), want at most %d", len(got), got, MaxColors)
	}
}

func TestDominantIgnoresTransparentPixels(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	// A transparent border around a solid blue middle, as a logo PNG has.
	band(img, 0, 40, color.RGBA{})
	band(img, 40, 60, color.RGBA{R: 0x20, G: 0x40, B: 0xa0, A: 0xff})
	band(img, 60, 100, color.RGBA{})

	got := Dominant(img)
	if len(got) != 1 || got[0] != "#2040a0" {
		t.Errorf("Dominant = %v, want only the opaque blue", got)
	}
}

func TestDominantOfNothing(t *testing.T) {
	if got := Dominant(nil); got != nil {
		t.Errorf("Dominant(nil) = %v, want nil", got)
	}
	if got := Dominant(image.NewRGBA(image.Rect(0, 0, 0, 0))); got != nil {
		t.Errorf("Dominant(empty) = %v, want nil", got)
	}
	fully := image.NewRGBA(image.Rect(0, 0, 10, 10))
	fill(fully, color.RGBA{})
	if got := Dominant(fully); got != nil {
		t.Errorf("Dominant(fully transparent) = %v, want nil", got)
	}
}

func TestDominantIsStableAcrossRuns(t *testing.T) {
	// Map iteration is random in Go, so a careless implementation returns
	// a different order each time for equally common colours.
	img := image.NewRGBA(image.Rect(0, 0, 90, 90))
	band(img, 0, 30, color.RGBA{R: 0xd0, G: 0x10, B: 0x10, A: 0xff})
	band(img, 30, 60, color.RGBA{R: 0x10, G: 0xd0, B: 0x10, A: 0xff})
	band(img, 60, 90, color.RGBA{R: 0x10, G: 0x10, B: 0xd0, A: 0xff})

	first := Dominant(img)
	for range 30 {
		if got := Dominant(img); !slices.Equal(got, first) {
			t.Fatalf("Dominant = %v on a later run, want %v every time", got, first)
		}
	}
}

func TestDominantSamplesLargeImagesWithoutChangingTheAnswer(t *testing.T) {
	// Well past maxSamples, so the sampling path runs. The answer must
	// still be the colour the image plainly is.
	img := image.NewRGBA(image.Rect(0, 0, 400, 600))
	fill(img, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff})
	band(img, 0, 450, color.RGBA{R: 0x8b, G: 0x2f, B: 0x2f, A: 0xff})

	if step := sampleStep(400, 600); step <= 1 {
		t.Fatalf("sampleStep(400, 600) = %d, want the sampling path to be used", step)
	}
	got := Dominant(img)
	if len(got) == 0 || got[0] != "#8b2f2f" {
		t.Errorf("Dominant = %v, want #8b2f2f first", got)
	}
}

func TestSampleStepNeverSkipsEverything(t *testing.T) {
	for _, tc := range []struct{ w, h int }{{1, 1}, {10, 10}, {1000, 1500}, {5000, 5000}} {
		if got := sampleStep(tc.w, tc.h); got < 1 {
			t.Errorf("sampleStep(%d, %d) = %d, want at least 1", tc.w, tc.h, got)
		}
	}
}

func TestValid(t *testing.T) {
	for _, s := range []string{"#000000", "#ffffff", "#2e6f40"} {
		if !Valid(s) {
			t.Errorf("Valid(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "#fff", "2e6f40", "#2E6F40", "#2e6f4g", "#2e6f400", "red"} {
		if Valid(s) {
			t.Errorf("Valid(%q) = true, want false", s)
		}
	}
}

func TestDominantOnlyEmitsValidColors(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 50, 50))
	band(img, 0, 25, color.RGBA{R: 0x01, G: 0x0a, B: 0xff, A: 0xff})
	band(img, 25, 50, color.RGBA{R: 0xfe, G: 0x00, B: 0x0b, A: 0xff})
	for _, c := range Dominant(img) {
		if !Valid(c) {
			t.Errorf("Dominant returned %q, which Valid rejects", c)
		}
	}
}
