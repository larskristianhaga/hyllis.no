package quip

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// oslo is the time zone the front page's clock quips are written for.
func oslo(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		t.Skipf("no tzdata available: %v", err)
	}
	return loc
}

// richFacts is a logged-in visitor with a big, varied library — enough to
// satisfy most of the library-based conditions at once.
func richFacts(now time.Time) Facts {
	return Facts{
		Now:                now,
		LoggedIn:           true,
		Total:              120,
		Unread:             45,
		Reading:            4,
		Read:               71,
		Pages:              38400,
		Authors:            83,
		TopAuthor:          "Jo Nesbø",
		TopAuthorCount:     9,
		OldestYear:         1954,
		NewestYear:         2025,
		AddedToday:         3,
		AddedThisWeek:      7,
		DaysSinceLastAdded: 0,
		NoCover:            6,
	}
}

func TestCandidatesAreWellFormed(t *testing.T) {
	seen := make(map[string]bool, len(candidates))
	facts := richFacts(time.Date(2026, 12, 15, 23, 30, 0, 0, oslo(t)))
	for _, c := range candidates {
		if c.id == "" {
			t.Fatal("candidate without an id")
		}
		if seen[c.id] {
			t.Errorf("duplicate candidate id %q", c.id)
		}
		seen[c.id] = true
		if c.weight < 1 {
			t.Errorf("%s: weight %d, want at least 1", c.id, c.weight)
		}
		if c.emoji == "" {
			t.Errorf("%s: no emoji", c.id)
		}
		if c.when == nil || c.text == nil {
			t.Fatalf("%s: incomplete candidate", c.id)
		}
		q := c.render(facts)
		if strings.TrimSpace(q.Text) == "" {
			t.Errorf("%s: empty text", c.id)
		}
		if q.ID != c.id {
			t.Errorf("%s: rendered as %q", c.id, q.ID)
		}
	}
}

// Pick must always have something to say: the front page shows the greeting
// unconditionally, at any hour, for any visitor.
func TestPickAlwaysSaysSomething(t *testing.T) {
	loc := oslo(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	for month := time.January; month <= time.December; month++ {
		for day := 1; day <= 28; day += 9 {
			for hour := range 24 {
				now := time.Date(2026, month, day, hour, 0, 0, 0, loc)
				for _, f := range []Facts{
					{Now: now},                           // logged out
					{Now: now, LoggedIn: true},           // empty library
					{Now: now, LoggedIn: true, Total: 1}, // one book
					richFacts(now),                       // a real library
				} {
					q := Pick(f, rnd)
					if q.Empty() {
						t.Fatalf("%s hour %d, total %d: no quip", month, hour, f.Total)
					}
					if q.Emoji == "" {
						t.Errorf("%s: quip %q without emoji", month, q.ID)
					}
				}
			}
		}
	}
}

// A visitor who is not logged in has no library, so no quip may mention one
// — whatever happens to be in the Facts struct.
func TestLoggedOutNeverSeesLibraryFacts(t *testing.T) {
	now := time.Date(2026, 6, 20, 14, 0, 0, 0, oslo(t))
	rich := richFacts(now)
	rich.LoggedIn = false

	bare := make(map[string]bool)
	for _, c := range fitting(Facts{Now: now}) {
		bare[c.id] = true
	}
	for _, c := range fitting(rich) {
		if !bare[c.id] {
			t.Errorf("quip %q fits a logged-out visitor only because of their library", c.id)
		}
	}
}

func TestEmptyLibraryQuipsNeedAnAccount(t *testing.T) {
	now := time.Date(2026, 6, 20, 14, 0, 0, 0, oslo(t))
	for _, c := range fitting(Facts{Now: now}) {
		if strings.HasPrefix(c.id, "empty_") {
			t.Errorf("%q offered to a visitor without an account", c.id)
		}
	}
	var found bool
	for _, c := range fitting(Facts{Now: now, LoggedIn: true}) {
		if strings.HasPrefix(c.id, "empty_") {
			found = true
		}
	}
	if !found {
		t.Error("a logged-in visitor with an empty shelf gets no empty-shelf quip")
	}
}

func TestNightQuipShowsTheClock(t *testing.T) {
	now := time.Date(2026, 12, 15, 2, 41, 0, 0, oslo(t))
	for _, c := range candidates {
		if c.id == "night_clock" {
			if !c.when(Facts{Now: now}) {
				t.Fatal("night_clock does not fit 02:41")
			}
			if got := c.render(Facts{Now: now}).Text; !strings.Contains(got, "02:41") {
				t.Errorf("text %q does not mention the time", got)
			}
			return
		}
	}
	t.Fatal("night_clock candidate is gone")
}

// The point of the feature is a different line on every visit.
func TestPickVaries(t *testing.T) {
	facts := richFacts(time.Date(2026, 12, 15, 23, 30, 0, 0, oslo(t)))
	rnd := rand.New(rand.NewPCG(42, 7))
	seen := make(map[string]int)
	for range 200 {
		seen[Pick(facts, rnd).ID]++
	}
	if len(seen) < 5 {
		t.Errorf("only %d distinct quips over 200 visits: %v", len(seen), seen)
	}
}

// A nil source is what the web app passes; it must not panic.
func TestPickWithGlobalSource(t *testing.T) {
	facts := richFacts(time.Date(2026, 12, 15, 9, 0, 0, 0, oslo(t)))
	if Pick(facts, nil).Empty() {
		t.Error("no quip from the global source")
	}
}

func TestNum(t *testing.T) {
	cases := map[int]string{
		0:       "0",
		7:       "7",
		999:     "999",
		1000:    "1 000",
		38400:   "38 400",
		1234567: "1 234 567",
		-5:      "-5",
	}
	for in, want := range cases {
		if got := num(in); got != want {
			t.Errorf("num(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestPlural(t *testing.T) {
	if got := plural(1, "bok", "bøker"); got != "bok" {
		t.Errorf("plural(1) = %q", got)
	}
	for _, n := range []int{0, 2, 17} {
		if got := plural(n, "bok", "bøker"); got != "bøker" {
			t.Errorf("plural(%d) = %q", n, got)
		}
	}
}
