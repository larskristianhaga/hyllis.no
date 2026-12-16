package book

import "testing"

func TestSpineMM(t *testing.T) {
	tests := []struct {
		name  string
		pages int
		want  int
	}{
		{"unknown page count falls back", 0, DefaultSpineMM},
		{"negative page count falls back", -10, DefaultSpineMM},
		{"a thin booklet is clamped up", 20, MinSpineMM},
		{"a 300-page paperback", 300, 20},
		{"a 600-page novel", 600, 36},
		{"a doorstopper is clamped down", 5000, MaxSpineMM},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Book{Pages: tt.pages}).SpineMM(); got != tt.want {
				t.Errorf("SpineMM() with %d pages = %d, want %d", tt.pages, got, tt.want)
			}
		})
	}
}

// Thicker books must never draw thinner than thinner ones, whatever the
// clamping does at the ends.
func TestSpineMMIsMonotonic(t *testing.T) {
	prev := 0
	for pages := 1; pages <= 2000; pages++ {
		got := (Book{Pages: pages}).SpineMM()
		if got < prev {
			t.Fatalf("SpineMM() dropped from %d to %d at %d pages", prev, got, pages)
		}
		prev = got
	}
}

func TestHeightMM(t *testing.T) {
	// A book whose binding nobody reported gets the fallback height.
	if got := (Book{Pages: 1000}).HeightMM(); got != DefaultHeightMM {
		t.Errorf("unknown binding: HeightMM() = %d, want %d", got, DefaultHeightMM)
	}
	if got := (Book{Format: "e-bok"}).HeightMM(); got != DefaultHeightMM {
		t.Errorf("unrecognised binding: HeightMM() = %d, want %d", got, DefaultHeightMM)
	}
	// The whole point of the field: a pocket is visibly shorter than a
	// hardback.
	pocket := Book{Format: FormatPocket}.HeightMM()
	hardback := Book{Format: FormatInnbundet}.HeightMM()
	if pocket >= hardback {
		t.Errorf("pocket (%d mm) should stand lower than innbundet (%d mm)", pocket, hardback)
	}
}

// A hardback's boards make it thicker than a paperback of the same length.
func TestSpineMMCountsHardbackBoards(t *testing.T) {
	soft := Book{Pages: 300, Format: FormatHeftet}.SpineMM()
	hard := Book{Pages: 300, Format: FormatInnbundet}.SpineMM()
	if hard <= soft {
		t.Errorf("innbundet = %d mm, heftet = %d mm; the hardback should be thicker", hard, soft)
	}
}

func TestNormalizeFormat(t *testing.T) {
	tests := map[string]string{
		"Pocket":                   FormatPocket,
		"  INNBUNDET  ":            FormatInnbundet,
		"Heftet":                   FormatHeftet,
		"Kartonert":                FormatKartonert,
		"E-Bok (EPUB), nedlastbar": "",
		"Lydbok, nedlastbar":       "",
		"Noe helt annet":           "",
		"":                         "",
	}
	for in, want := range tests {
		if got := NormalizeFormat(in); got != want {
			t.Errorf("NormalizeFormat(%q) = %q, want %q", in, got, want)
		}
		if !ValidFormat(NormalizeFormat(in)) {
			t.Errorf("NormalizeFormat(%q) produced an invalid format", in)
		}
	}
}
