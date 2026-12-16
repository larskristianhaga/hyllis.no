package book

import "strings"

// Canonical binding formats. Only physical bindings get a value: an e-book
// or an audiobook has no spine to put on a shelf, so those stay "".
const (
	FormatPocket     = "pocket"
	FormatHeftet     = "heftet"
	FormatFleksibind = "fleksibind"
	FormatKartonert  = "kartonert"
	FormatInnbundet  = "innbundet"
	FormatSpiral     = "spiral"
)

// formatAliases maps the words Norwegian booksellers use onto the
// canonical values. Matching is on the lowercased label's prefix, because
// the labels carry trailing detail ("E-Bok (EPUB), nedlastbar").
var formatAliases = []struct {
	prefix string
	format string
}{
	{"pocket", FormatPocket},
	{"heftet", FormatHeftet},
	{"fleksibind", FormatFleksibind},
	{"kartonert", FormatKartonert},
	{"innbundet", FormatInnbundet},
	{"spiral", FormatSpiral},
	// Everything below is deliberately mapped to no format: these are
	// files, not objects on a shelf.
	{"e-bok", ""},
	{"ebok", ""},
	{"lydbok", ""},
	{"lydfil", ""},
	{"nedlastbar", ""},
}

// NormalizeFormat turns a provider's binding label into one of the
// canonical formats, or "" when it is unknown or not a physical book.
func NormalizeFormat(label string) string {
	l := strings.ToLower(strings.TrimSpace(label))
	if l == "" {
		return ""
	}
	for _, a := range formatAliases {
		if strings.HasPrefix(l, a.prefix) {
			return a.format
		}
	}
	return ""
}

// ValidFormat reports whether f is a canonical format. The empty string is
// valid: most books have no known binding.
func ValidFormat(f string) bool {
	switch f {
	case "", FormatPocket, FormatHeftet, FormatFleksibind, FormatKartonert, FormatInnbundet, FormatSpiral:
		return true
	}
	return false
}
