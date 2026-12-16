package webapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/backfill"
)

// asUser runs h with a verified session for email, the way the auth
// middleware would have left the request.
func asUser(h http.HandlerFunc, method, target, email string, form url.Values) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, target, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	claims := auth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u1"}, Email: email}
	r = r.WithContext(auth.ContextWithSession(r.Context(), claims, "tok"))
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

func TestParseAdmins(t *testing.T) {
	a := ParseAdmins(" Lars@Example.NO , andre@example.no ,, ")
	if len(a) != 2 {
		t.Fatalf("ParseAdmins = %v, want two addresses", a)
	}
	if !a["lars@example.no"] || !a["andre@example.no"] {
		t.Errorf("ParseAdmins = %v, want both lower-cased and trimmed", a)
	}
	if got := ParseAdmins(""); len(got) != 0 {
		t.Errorf("ParseAdmins(\"\") = %v, want empty", got)
	}
	if got := ParseAdmins("  ,  "); len(got) != 0 {
		t.Errorf("ParseAdmins of only separators = %v, want empty", got)
	}
}

func TestAdminPageIsServedToAnAdmin(t *testing.T) {
	h := newAdminStack(t)
	rec := asUser(h.requireAdmin(h.adminPage), http.MethodGet, "/admin", "u1@example.com", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Etterfylling") {
		t.Errorf("admin page did not render its form: %s", rec.Body.String())
	}
}

func TestAdminRoutesAre404ForEveryoneElse(t *testing.T) {
	h := newAdminStack(t)
	routes := []struct {
		name    string
		handler http.HandlerFunc
		method  string
		target  string
	}{
		{"page", h.adminPage, http.MethodGet, "/admin"},
		{"status", h.adminBackfillStatus, http.MethodGet, "/admin/backfill"},
		{"start", h.adminBackfill, http.MethodPost, "/admin/backfill"},
		{"stop", h.adminBackfillStop, http.MethodPost, "/admin/backfill/stop"},
	}
	for _, rt := range routes {
		rec := asUser(h.requireAdmin(rt.handler), rt.method, rt.target, "someone@example.com", url.Values{})
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s as a non-admin = %d, want 404", rt.name, rec.Code)
		}
	}
	// And nothing was started by the refused POST.
	if st := h.runner.status(); st.Running || st.Ran {
		t.Errorf("a refused request started a run: %+v", st)
	}
}

func TestNoAllowlistMeansNobodyIsAnAdmin(t *testing.T) {
	// Forgetting to set ADMIN_EMAILS must close the page, not open it.
	h := newStack(t)
	rec := asUser(h.requireAdmin(h.adminPage), http.MethodGet, "/admin", "u1@example.com", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /admin with no allowlist = %d, want 404", rec.Code)
	}
}

func TestAdminWithoutASessionIsRefused(t *testing.T) {
	h := newAdminStack(t)
	// No session on the context at all, as an unauthenticated request has.
	r := httptest.NewRequest(http.MethodGet, "/admin", nil)
	rec := httptest.NewRecorder()
	h.requireAdmin(h.adminPage)(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /admin with no session = %d, want 404", rec.Code)
	}
}

func TestAdminDelayIsClamped(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", defaultAdminDelay},
		{"not a number", defaultAdminDelay},
		{"0", minAdminDelay},
		{"-5000", minAdminDelay},
		{"50", minAdminDelay},
		{"500", 500 * time.Millisecond},
		{"999999", maxAdminDelay},
	}
	for _, c := range cases {
		if got := adminDelay(c.in); got != c.want {
			t.Errorf("adminDelay(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// --- the runner ---------------------------------------------------------

func TestRunnerReportsProgressAndThenTheResult(t *testing.T) {
	var r adminRunner
	release := make(chan struct{})
	started := r.start(func(ctx context.Context, o backfill.Options) (*backfill.Result, error) {
		o.Progress(backfill.Result{Scanned: 10, Candidates: 4, LookedUp: 2,
			Fields: map[string]int{"format": 2}})
		<-release
		return &backfill.Result{Scanned: 10, Candidates: 4, LookedUp: 4, Enriched: 3,
			Fields: map[string]int{"format": 3, "cover_colors": 1}}, nil
	}, backfill.Options{DryRun: true})
	if !started {
		t.Fatal("start returned false for an idle runner")
	}

	// Mid-run the page sees the counts so far and a progress percentage.
	deadline := time.Now().Add(2 * time.Second)
	var st adminRunStatus
	for time.Now().Before(deadline) {
		if st = r.status(); st.Result.LookedUp == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st.Result.LookedUp != 2 {
		t.Fatalf("status mid-run = %+v, want the progress callback's counts", st)
	}
	if !st.Running || !st.DryRun {
		t.Errorf("status mid-run = %+v, want a running dry run", st)
	}
	if st.Progress != 50 {
		t.Errorf("Progress = %d%%, want 50 (2 of 4)", st.Progress)
	}

	close(release)
	for time.Now().Before(deadline) {
		if st = r.status(); !st.Running {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st.Running {
		t.Fatal("run never finished")
	}
	if st.Result.Enriched != 3 || st.Result.LookedUp != 4 {
		t.Errorf("final status = %+v, want the returned result", st)
	}
	// Fields come back commonest first, so polling doesn't reshuffle them.
	if len(st.Fields) != 2 || st.Fields[0].Name != "format" || st.Fields[1].Name != "cover_colors" {
		t.Errorf("Fields = %+v, want format (3) before cover_colors (1)", st.Fields)
	}
}

func TestOnlyOneRunAtATime(t *testing.T) {
	var r adminRunner
	release := make(chan struct{})
	calls := 0
	run := func(ctx context.Context, o backfill.Options) (*backfill.Result, error) {
		calls++
		<-release
		return &backfill.Result{}, nil
	}
	if !r.start(run, backfill.Options{}) {
		t.Fatal("first start returned false")
	}
	// Wait until it is really going, then try to start another.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !r.status().Running {
		time.Sleep(5 * time.Millisecond)
	}
	if r.start(run, backfill.Options{}) {
		t.Error("second start returned true while a run was going")
	}
	close(release)
	for time.Now().Before(deadline) && r.status().Running {
		time.Sleep(5 * time.Millisecond)
	}
	if calls != 1 {
		t.Errorf("the walk ran %d times, want 1", calls)
	}
	// Once it is done, another run may start.
	release2 := make(chan struct{})
	close(release2)
	if !r.start(func(context.Context, backfill.Options) (*backfill.Result, error) {
		return &backfill.Result{}, nil
	}, backfill.Options{}) {
		t.Error("start returned false after the previous run finished")
	}
}

func TestStopCancelsTheRunAndSaysSo(t *testing.T) {
	var r adminRunner
	r.start(func(ctx context.Context, o backfill.Options) (*backfill.Result, error) {
		<-ctx.Done()
		return &backfill.Result{LookedUp: 7}, ctx.Err()
	}, backfill.Options{})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !r.status().Running {
		time.Sleep(5 * time.Millisecond)
	}
	r.stop()
	for time.Now().Before(deadline) && r.status().Running {
		time.Sleep(5 * time.Millisecond)
	}

	st := r.status()
	if st.Running {
		t.Fatal("run did not stop")
	}
	if !st.Stopped {
		t.Errorf("status = %+v, want it marked as stopped", st)
	}
	// A cancelled run is not an error to show the user: they asked for it.
	if st.Error != "" {
		t.Errorf("Error = %q, want none for a run the user stopped", st.Error)
	}
	if st.Result.LookedUp != 7 {
		t.Errorf("Result = %+v, want the counts it got to", st.Result)
	}
}

func TestAFailedRunShowsItsError(t *testing.T) {
	var r adminRunner
	r.start(func(context.Context, backfill.Options) (*backfill.Result, error) {
		return &backfill.Result{}, errors.New("database down")
	}, backfill.Options{})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := r.status(); st.Ran && !st.Running {
			if st.Error != "database down" {
				t.Errorf("Error = %q, want the failure shown", st.Error)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("run never finished")
}

func TestStartingARunReadsTheFormAndAnswersWithTheStatusPartial(t *testing.T) {
	h := newAdminStack(t)
	rec := asUser(h.requireAdmin(h.adminBackfill), http.MethodPost, "/admin/backfill", "u1@example.com",
		url.Values{"dry_run": {"1"}, "all": {"1"}, "limit": {"25"}, "delay_ms": {"100"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /admin/backfill = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `id="admin-run"`) {
		t.Errorf("response is not the status partial: %s", rec.Body.String())
	}

	// The shelf is empty, so the run finishes at once; what matters is
	// that the options came off the form.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && h.runner.status().Running {
		time.Sleep(5 * time.Millisecond)
	}
	h.runner.mu.Lock()
	opts := h.runner.opts
	h.runner.mu.Unlock()
	if !opts.DryRun || !opts.All || opts.Limit != 25 || opts.Delay != 100*time.Millisecond {
		t.Errorf("options = %+v, want the form's values", opts)
	}
}

func TestTheStatusPartialPollsOnlyWhileARunIsGoing(t *testing.T) {
	h := newAdminStack(t)
	idle := asUser(h.requireAdmin(h.adminBackfillStatus), http.MethodGet, "/admin/backfill", "u1@example.com", nil)
	if strings.Contains(idle.Body.String(), "hx-trigger") {
		t.Errorf("the idle page keeps polling: %s", idle.Body.String())
	}

	release := make(chan struct{})
	defer close(release)
	h.runner.start(func(ctx context.Context, o backfill.Options) (*backfill.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &backfill.Result{}, nil
	}, backfill.Options{})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !h.runner.status().Running {
		time.Sleep(5 * time.Millisecond)
	}

	busy := asUser(h.requireAdmin(h.adminBackfillStatus), http.MethodGet, "/admin/backfill", "u1@example.com", nil)
	if !strings.Contains(busy.Body.String(), "hx-trigger") {
		t.Errorf("a running page does not poll: %s", busy.Body.String())
	}
}
