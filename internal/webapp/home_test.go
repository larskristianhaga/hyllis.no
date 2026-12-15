package webapp

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/quip"
	"github.com/larskristianhaga/hyllis.no/internal/shelf"
)

// quipParagraph matches the rendered greeting: the emoji span followed by
// the line itself.
var quipParagraph = regexp.MustCompile(`(?s)class="hero__quip">\s*<span class="hero__quip-emoji" aria-hidden="true">([^<]+)</span>(.*?)</p>`)

func quipOf(t *testing.T, body string) (emoji, text string) {
	t.Helper()
	m := quipParagraph.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no greeting rendered in:\n%s", body)
	}
	return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
}

// Every visit to the front page gets a greeting — including a visitor who is
// not logged in, who has no library to say anything about.
func TestHomeShowsAQuip(t *testing.T) {
	h := newStack(t)

	rec := httptest.NewRecorder()
	h.home(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("logged-out home = %d", rec.Code)
	}
	emoji, text := quipOf(t, rec.Body.String())
	if emoji == "" || text == "" {
		t.Errorf("logged-out greeting = %q %q", emoji, text)
	}

	rec = call(h.home, http.MethodGet, "/", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("logged-in home = %d", rec.Code)
	}
	if emoji, text = quipOf(t, rec.Body.String()); emoji == "" || text == "" {
		t.Errorf("logged-in greeting = %q %q", emoji, text)
	}
}

func TestQuipFacts(t *testing.T) {
	now := time.Date(2026, 12, 15, 23, 30, 0, 0, time.UTC)
	got := quipFacts(now, shelf.Stats{
		Total: 12, Unread: 5, Reading: 2, Read: 5,
		Pages: 3400, Authors: 9,
		TopAuthor: "Jo Nesbø", TopAuthorCount: 3,
		OldestYear: 1890, NewestYear: 2024,
		AddedToday: 1, AddedThisWeek: 4,
		LastAdded: now.AddDate(0, 0, -40),
		NoCover:   2,
	})
	want := quip.Facts{
		Now: now, LoggedIn: true,
		Total: 12, Unread: 5, Reading: 2, Read: 5,
		Pages: 3400, Authors: 9,
		TopAuthor: "Jo Nesbø", TopAuthorCount: 3,
		OldestYear: 1890, NewestYear: 2024,
		AddedToday: 1, AddedThisWeek: 4,
		DaysSinceLastAdded: 40,
		NoCover:            2,
	}
	if got != want {
		t.Errorf("quipFacts =\n%+v\nwant\n%+v", got, want)
	}
}

// An empty library has never had a book added, which is not "added a very
// long time ago".
func TestQuipFactsEmptyLibrary(t *testing.T) {
	got := quipFacts(time.Now(), shelf.Stats{})
	if got.DaysSinceLastAdded != -1 {
		t.Errorf("DaysSinceLastAdded = %d, want -1", got.DaysSinceLastAdded)
	}
	if !got.LoggedIn || got.Total != 0 {
		t.Errorf("facts = %+v", got)
	}
}

// A clock skew must not turn into "added in the future".
func TestQuipFactsClampsFutureTimestamps(t *testing.T) {
	now := time.Now()
	got := quipFacts(now, shelf.Stats{Total: 1, LastAdded: now.Add(2 * time.Hour)})
	if got.DaysSinceLastAdded != 0 {
		t.Errorf("DaysSinceLastAdded = %d, want 0", got.DaysSinceLastAdded)
	}
}

func TestLocalTimeIsOslo(t *testing.T) {
	// tzdata is embedded in the binary, so this must work in the
	// distroless image too — a UTC fallback would make the clock-based
	// greetings an hour or two wrong.
	if name := localTime().String(); name != "Europe/Oslo" {
		t.Errorf("localTime = %q, want Europe/Oslo", name)
	}
	if now().Location() != localTime() {
		t.Error("now() is not in the local zone")
	}
}
