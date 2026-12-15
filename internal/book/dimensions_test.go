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
	// Every book is the same height until a provider gives us the binding
	// format; see this file's package comment.
	if got := (Book{Pages: 1000}).HeightMM(); got != DefaultHeightMM {
		t.Errorf("HeightMM() = %d, want %d", got, DefaultHeightMM)
	}
}
