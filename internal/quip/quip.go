// Package quip builds the small, light-hearted Norwegian greeting shown on
// the front page — "late night reading"-aktige kommentarer basert på klokka,
// kalenderen og hvordan bokhylla faktisk ser ut.
//
// The package is dependency-free and pure: Pick takes a snapshot of facts
// about the visitor's clock and library and returns one line that fits.
// Nothing here touches the database, the clock or the request — the web app
// gathers the facts (see shelf.Stats) and renders the result.
package quip

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// Facts is everything a quip may be built from: the visitor's local time
// plus whole-library counts. The zero value describes a logged-out visitor
// with no library, which still yields clock- and calendar-based quips.
type Facts struct {
	// Now is the visitor's local time (Europe/Oslo), so hour-of-day and
	// month quips read the way the visitor experiences them.
	Now time.Time
	// LoggedIn gates every quip that talks about "hylla di" — a logged-out
	// visitor has no library, which is not the same as an empty one.
	LoggedIn bool

	Total   int
	Unread  int
	Reading int
	Read    int
	// Pages is the summed page count of the books that have one.
	Pages int
	// Authors is the number of distinct authors in the library.
	Authors int
	// TopAuthor is the most-owned author, TopAuthorCount their book count.
	TopAuthor      string
	TopAuthorCount int
	// OldestYear and NewestYear bound the known publication years, 0 when
	// no book has a year.
	OldestYear int
	NewestYear int
	// AddedToday and AddedThisWeek count recently added books.
	AddedToday    int
	AddedThisWeek int
	// DaysSinceLastAdded is how long ago the newest book was added, -1 for
	// an empty library.
	DaysSinceLastAdded int
	// NoCover counts books without a cover image.
	NoCover int
}

// Quip is one rendered greeting: a decorative emoji and the line itself.
// The zero Quip means "nothing to say" and should not be rendered.
type Quip struct {
	// ID names the candidate it came from. Useful in tests and logs; never
	// shown to the visitor.
	ID    string
	Emoji string
	Text  string
}

// Empty reports whether q is the zero Quip.
func (q Quip) Empty() bool { return q.Text == "" }

// Pick chooses one of the quips that fit f, at random, so a reload gives a
// new line. rnd may be nil, in which case the global source is used. It
// returns the zero Quip only if nothing fits at all.
func Pick(f Facts, rnd *rand.Rand) Quip {
	pool := fitting(f)
	if len(pool) == 0 {
		return Quip{}
	}
	total := 0
	for _, c := range pool {
		total += c.weight
	}
	n := intN(rnd, total)
	for _, c := range pool {
		if n < c.weight {
			return c.render(f)
		}
		n -= c.weight
	}
	return pool[len(pool)-1].render(f)
}

// fitting returns every candidate whose condition holds for f.
func fitting(f Facts) []candidate {
	out := make([]candidate, 0, 8)
	for _, c := range candidates {
		if c.when(f) {
			out = append(out, c)
		}
	}
	return out
}

func intN(rnd *rand.Rand, n int) int {
	if n <= 1 {
		return 0
	}
	if rnd == nil {
		return rand.IntN(n)
	}
	return rnd.IntN(n)
}

// candidate is one possible greeting: when it applies, how often it should
// win among the others that apply, and the line itself.
type candidate struct {
	id    string
	emoji string
	// weight biases the draw: 1 is an ordinary line, 2 one we like showing
	// (the clock-based ones the feature was asked for), 3 a rare find that
	// deserves to surface when it finally applies.
	weight int
	when   func(Facts) bool
	// text renders the line. It may use f, but must not depend on anything
	// outside it.
	text func(Facts) string
}

func (c candidate) render(f Facts) Quip {
	return Quip{ID: c.id, Emoji: c.emoji, Text: c.text(f)}
}

// --- conditions --------------------------------------------------------

// between reports whether f's hour of day is in [from, to], inclusive.
func between(from, to int) func(Facts) bool {
	return func(f Facts) bool {
		h := f.Now.Hour()
		return h >= from && h <= to
	}
}

func weekday(d time.Weekday) func(Facts) bool {
	return func(f Facts) bool { return f.Now.Weekday() == d }
}

func months(ms ...time.Month) func(Facts) bool {
	return func(f Facts) bool {
		for _, m := range ms {
			if f.Now.Month() == m {
				return true
			}
		}
		return false
	}
}

// shelf wraps a condition so it only applies to a logged-in visitor with at
// least one book — every line that talks about the visitor's own shelf.
func shelf(cond func(Facts) bool) func(Facts) bool {
	return func(f Facts) bool { return f.LoggedIn && f.Total > 0 && cond(f) }
}

// always fits anyone, logged in or not.
func always(Facts) bool { return true }

// --- the quips ---------------------------------------------------------

// candidates is the whole pool, grouped by what it keys off. Order only
// affects the (deterministic) order fitting returns them in; the draw is
// weighted-random, so adding a line anywhere is safe.
var candidates = []candidate{
	// Klokka: natta
	{id: "night_clock", emoji: "🌙", weight: 2, when: between(0, 4), text: func(f Facts) string {
		return "Klokka er " + f.Now.Format("15:04") + " og du steller med bokhylla. Det kalles nattlesing på høyt nivå."
	}},
	{id: "night_owl", emoji: "🦉", weight: 2, when: between(0, 4), text: func(Facts) string {
		return "Alle andre sover. Du og bøkene har tydeligvis noe på gang."
	}},
	{id: "night_one_more", emoji: "🕯️", weight: 2, when: between(0, 4), text: func(Facts) string {
		return "«Bare ett kapittel til», sa du. Det er to timer siden."
	}},

	// Klokka: grytidlig
	{id: "early_bird", emoji: "🌅", weight: 2, when: between(5, 7), text: func(Facts) string {
		return "Oppe før både bokhandelen og forlaget. Respekt."
	}},
	{id: "early_quiet", emoji: "🤫", weight: 2, when: between(5, 7), text: func(Facts) string {
		return "Verdens roligste lesetid er akkurat nå, før alle andre våkner."
	}},

	// Klokka: morgen
	{id: "morning_coffee", emoji: "☕", weight: 2, when: between(8, 10), text: func(Facts) string {
		return "God morgen! Kaffen er varm og hylla står klar."
	}},
	{id: "morning_first_page", emoji: "📖", weight: 2, when: between(8, 10), text: func(Facts) string {
		return "Dagens første side er alltid den beste."
	}},

	// Klokka: midt på dagen
	{id: "lunch_reading", emoji: "🥪", weight: 2, when: between(11, 13), text: func(Facts) string {
		return "Lunsjlesing er grovt undervurdert."
	}},
	{id: "midday_break", emoji: "⏸️", weight: 2, when: between(11, 13), text: func(Facts) string {
		return "Midt på dagen, midt i en bok. Helt som det skal være."
	}},

	// Klokka: ettermiddag
	{id: "afternoon_ten_pages", emoji: "🔟", weight: 2, when: between(14, 17), text: func(Facts) string {
		return "Perfekt tidspunkt for «bare ti sider til»."
	}},
	{id: "afternoon_shelf", emoji: "🧺", weight: 2, when: between(14, 17), text: func(Facts) string {
		return "Ettermiddag: den udramatiske, undervurderte lesetimen."
	}},

	// Klokka: kveld
	{id: "evening_sofa", emoji: "🛋️", weight: 2, when: between(18, 21), text: func(Facts) string {
		return "Kveldskos: sofa, teppe, bok. I den rekkefølgen."
	}},
	{id: "evening_tv", emoji: "📺", weight: 2, when: between(18, 21), text: func(Facts) string {
		return "TV-en kan vente. Det kan ikke kapittel 12."
	}},

	// Klokka: seint
	{id: "late_bedtime", emoji: "🌜", weight: 2, when: between(22, 23), text: func(Facts) string {
		return "Sengetid snart. Eller etter dette kapittelet. Vi vet hvordan det går."
	}},
	{id: "late_night_reading", emoji: "🔦", weight: 2, when: between(22, 23), text: func(Facts) string {
		return "Late night reading-modus aktivert. Husk leselampa."
	}},

	// Ukedag
	{id: "monday", emoji: "💪", weight: 1, when: weekday(time.Monday), text: func(Facts) string {
		return "Mandag. En god bok gjør uka merkbart kortere."
	}},
	{id: "wednesday", emoji: "📚", weight: 1, when: weekday(time.Wednesday), text: func(Facts) string {
		return "Onsdag — lillelørdag for lesehester."
	}},
	{id: "friday", emoji: "🛍️", weight: 1, when: weekday(time.Friday), text: func(Facts) string {
		return "Fredag! Innom bokhandelen på vei hjem? Vi dømmer ingen."
	}},
	{id: "saturday", emoji: "🎉", weight: 1, when: weekday(time.Saturday), text: func(Facts) string {
		return "Lørdag: ingen møter, ingen frister, bare bøker."
	}},
	{id: "sunday", emoji: "🫖", weight: 1, when: weekday(time.Sunday), text: func(Facts) string {
		return "Søndag er verdens mest legitime unnskyldning for å lese hele dagen."
	}},

	// Årstid og måned
	{id: "christmas_eve", emoji: "🎁", weight: 3, when: func(f Facts) bool {
		return f.Now.Month() == time.December && f.Now.Day() == 24
	}, text: func(Facts) string {
		return "God jul! Får du bøker i år, vet du hva du skal gjøre med strekkodene."
	}},
	{id: "december", emoji: "🎄", weight: 1, when: months(time.December), text: func(Facts) string {
		return "Desember: julekrim, pepperkaker og en hylle som vokser."
	}},
	{id: "january", emoji: "✨", weight: 1, when: months(time.January), text: func(Facts) string {
		return "Nytt år, nye lesemål. Hylla er i hvert fall klar."
	}},
	{id: "winter", emoji: "❄️", weight: 1, when: months(time.February, time.March), text: func(Facts) string {
		return "Vinterkveld, varmt teppe, tjukk bok. Formelen er ikke komplisert."
	}},
	{id: "spring", emoji: "🌱", weight: 1, when: months(time.April, time.May), text: func(Facts) string {
		return "Våren er her, men inne er det fortsatt lesevær."
	}},
	{id: "summer", emoji: "🏖️", weight: 1, when: months(time.June, time.July, time.August), text: func(Facts) string {
		return "Sommer betyr ferielesing. Pakk minst tre bøker for mange."
	}},
	{id: "autumn", emoji: "🍂", weight: 1, when: months(time.September, time.October, time.November), text: func(Facts) string {
		return "Høst, regn og lesestue. Sesongen er offisielt i gang."
	}},

	// Tom hylle
	{id: "empty_camera", emoji: "📷", weight: 3, when: func(f Facts) bool { return f.LoggedIn && f.Total == 0 }, text: func(Facts) string {
		return "Hylla er tom, men kameraet er ladet. Skann den første boka!"
	}},
	{id: "empty_start", emoji: "🌱", weight: 3, when: func(f Facts) bool { return f.LoggedIn && f.Total == 0 }, text: func(Facts) string {
		return "Null bøker foreløpig. Alle store samlinger startet nøyaktig her."
	}},
	{id: "first_book", emoji: "📗", weight: 3, when: func(f Facts) bool { return f.LoggedIn && f.Total == 1 }, text: func(Facts) string {
		return "Én bok i hylla. Den ser litt ensom ut, for å være ærlig."
	}},

	// Milepæler
	{id: "round_number", emoji: "🎯", weight: 3, when: shelf(func(f Facts) bool {
		return f.Total >= 10 && f.Total%10 == 0
	}), text: func(f Facts) string {
		return "Nøyaktig " + num(f.Total) + " bøker i hylla. Rundt tall gjør noe med en."
	}},
	{id: "hundred_club", emoji: "🏛️", weight: 2, when: shelf(func(f Facts) bool { return f.Total >= 100 }), text: func(f Facts) string {
		return num(f.Total) + " bøker. Dette er offisielt et bibliotek, ikke en bokhylle."
	}},
	{id: "dewey", emoji: "🗂️", weight: 3, when: shelf(func(f Facts) bool { return f.Total >= 500 }), text: func(f Facts) string {
		return num(f.Total) + " bøker. Har du vurdert Dewey-desimalsystemet?"
	}},

	// Uleste
	{id: "unread_patient", emoji: "⏳", weight: 1, when: shelf(func(f Facts) bool { return f.Unread >= 5 }), text: func(f Facts) string {
		return num(f.Unread) + " uleste bøker venter på deg. De er tålmodige."
	}},
	{id: "tsundoku", emoji: "🗼", weight: 2, when: shelf(func(f Facts) bool { return f.Unread >= 15 }), text: func(f Facts) string {
		return num(f.Unread) + " uleste. Japanerne har et eget ord for dette: tsundoku."
	}},
	{id: "pension_plan", emoji: "📚", weight: 3, when: shelf(func(f Facts) bool { return f.Unread >= 40 }), text: func(f Facts) string {
		return num(f.Unread) + " uleste bøker. Det er ikke en bokhylle lenger, det er en pensjonsplan."
	}},
	{id: "nothing_unread", emoji: "🏅", weight: 3, when: shelf(func(f Facts) bool { return f.Unread == 0 }), text: func(Facts) string {
		return "Null uleste bøker. Hvem er du, og hvordan får du det til?"
	}},

	// Pågående lesing
	{id: "one_in_progress", emoji: "🔖", weight: 1, when: shelf(func(f Facts) bool { return f.Reading == 1 }), text: func(Facts) string {
		return "Du har én bok i gang. Den ligger der fortsatt, altså."
	}},
	{id: "juggling", emoji: "🤹", weight: 2, when: shelf(func(f Facts) bool { return f.Reading >= 3 }), text: func(f Facts) string {
		return num(f.Reading) + " bøker i gang samtidig. Enten er du effektiv, eller så husker du ingen av dem."
	}},

	// Leste
	{id: "read_log", emoji: "✅", weight: 1, when: shelf(func(f Facts) bool { return f.Read >= 1 && f.Read < 10 }), text: func(f Facts) string {
		return num(f.Read) + " " + plural(f.Read, "bok", "bøker") + " lest og registrert. Hylla fører regnskap."
	}},
	{id: "read_many", emoji: "🏆", weight: 2, when: shelf(func(f Facts) bool { return f.Read >= 10 }), text: func(f Facts) string {
		return num(f.Read) + " leste bøker. Det begynner å ligne en merittliste."
	}},

	// Sider
	{id: "paper_stack", emoji: "📏", weight: 2, when: shelf(func(f Facts) bool { return f.Pages >= 1000 }), text: func(f Facts) string {
		return num(f.Pages) + " sider til sammen — rundt " + num(max(f.Pages/100, 1)) + " cm med papir hvis du stabler dem."
	}},
	{id: "reading_days", emoji: "⏱️", weight: 2, when: shelf(func(f Facts) bool { return f.Pages >= 5000 }), text: func(f Facts) string {
		return num(f.Pages) + " sider i hylla. I femti sider om dagen er du ferdig om " + num(f.Pages/50) + " dager."
	}},

	// Forfattere
	{id: "favourite_author", emoji: "🤓", weight: 2, when: shelf(func(f Facts) bool {
		return f.TopAuthorCount >= 3 && f.TopAuthor != ""
	}), text: func(f Facts) string {
		return fmt.Sprintf("%s har %s bøker i hylla di. Fan, eller abonnement?", f.TopAuthor, num(f.TopAuthorCount))
	}},
	{id: "author_devotion", emoji: "💌", weight: 3, when: shelf(func(f Facts) bool {
		return f.TopAuthorCount >= 7 && f.TopAuthor != ""
	}), text: func(f Facts) string {
		return num(f.TopAuthorCount) + " bøker av " + f.TopAuthor + ". Dere to har definitivt noe på gang."
	}},
	{id: "all_different", emoji: "🌍", weight: 2, when: shelf(func(f Facts) bool {
		return f.Total >= 8 && f.Authors == f.Total
	}), text: func(f Facts) string {
		return num(f.Total) + " bøker, " + num(f.Authors) + " forskjellige forfattere. Null gjentakelser."
	}},

	// Årstall
	{id: "old_book", emoji: "👴", weight: 2, when: shelf(func(f Facts) bool {
		return f.OldestYear > 0 && f.Now.Year()-f.OldestYear >= 50
	}), text: func(f Facts) string {
		return fmt.Sprintf("Den eldste boka di er fra %d. Den har sett ting.", f.OldestYear)
	}},
	{id: "year_span", emoji: "🕰️", weight: 2, when: shelf(func(f Facts) bool {
		return f.OldestYear > 0 && f.NewestYear-f.OldestYear >= 60
	}), text: func(f Facts) string {
		return fmt.Sprintf("Hylla spenner over %s år med utgivelser, fra %d til %d. Det er bredde.",
			num(f.NewestYear-f.OldestYear), f.OldestYear, f.NewestYear)
	}},

	// Aktivitet
	{id: "busy_today", emoji: "🛒", weight: 3, when: shelf(func(f Facts) bool { return f.AddedToday >= 3 }), text: func(f Facts) string {
		return num(f.AddedToday) + " bøker skannet i dag. Noen har tydeligvis vært i bokhandelen."
	}},
	{id: "busy_week", emoji: "📈", weight: 2, when: shelf(func(f Facts) bool {
		return f.AddedToday < 3 && f.AddedThisWeek >= 5
	}), text: func(f Facts) string {
		return num(f.AddedThisWeek) + " nye bøker denne uka. Hylla holder knapt følge."
	}},
	{id: "missed_you", emoji: "🕸️", weight: 2, when: shelf(func(f Facts) bool {
		return f.DaysSinceLastAdded >= 30 && f.DaysSinceLastAdded < 180
	}), text: func(f Facts) string {
		return "Det er " + num(f.DaysSinceLastAdded) + " dager siden forrige bok. Hylla savner deg."
	}},
	{id: "long_time", emoji: "👻", weight: 3, when: shelf(func(f Facts) bool { return f.DaysSinceLastAdded >= 180 }), text: func(Facts) string {
		return "Over et halvt år siden sist. Bøkene har begynt å snakke om deg."
	}},

	// Manglende data
	{id: "no_cover", emoji: "🙈", weight: 1, when: shelf(func(f Facts) bool { return f.NoCover >= 1 }), text: func(f Facts) string {
		return num(f.NoCover) + " " + plural(f.NoCover, "bok mangler", "bøker mangler") + " omslag. De føler seg litt nakne."
	}},

	// Siste utvei: gjelder alle, alltid, så Pick aldri står tom.
	{id: "fallback_shelf", emoji: "📚", weight: 1, when: always, text: func(Facts) string {
		return "Hylla står der den skal. Skal vi legge til noe nytt?"
	}},
}

// --- formatting --------------------------------------------------------

// num formats n with a non-breaking space as thousands separator, the
// Norwegian convention ("1 200").
func num(n int) string {
	s := fmt.Sprintf("%d", n)
	if n < 0 {
		return s
	}
	var b strings.Builder
	for i, digit := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteRune(' ')
		}
		b.WriteRune(digit)
	}
	return b.String()
}

// plural picks the singular or plural form for n.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
