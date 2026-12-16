package webapp

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/auth"
	"github.com/larskristianhaga/hyllis.no/internal/backfill"
)

// Admins is the set of people allowed on /admin, read from ADMIN_EMAILS on
// the web app (a comma-separated list, case and spacing ignored).
//
// The address is the "email" claim of the Supabase-signed access token, so
// it cannot be set by whoever is asking — but it is still only as good as
// Supabase's word that the address belongs to them, which is why this is an
// allowlist of specific people rather than a role anyone could acquire.
// With the variable unset, nobody is an admin and /admin does not exist:
// forgetting to configure it must not open the page to everyone.
type Admins map[string]bool

// AdminsFromEnv reads the allowlist from ADMIN_EMAILS.
func AdminsFromEnv() Admins { return ParseAdmins(os.Getenv("ADMIN_EMAILS")) }

// ParseAdmins turns a comma-separated list of addresses into an Admins.
func ParseAdmins(list string) Admins {
	out := Admins{}
	for _, part := range strings.Split(list, ",") {
		if e := strings.ToLower(strings.TrimSpace(part)); e != "" {
			out[e] = true
		}
	}
	return out
}

// Allows reports whether this request's verified session belongs to an
// admin.
func (a Admins) Allows(r *http.Request) bool {
	if len(a) == 0 {
		return false
	}
	claims, ok := auth.UserFromContext(r.Context())
	if !ok {
		return false
	}
	return a[strings.ToLower(strings.TrimSpace(claims.Email))]
}

// requireAdmin answers 404 rather than 403 for everyone else: the page is
// not a locked door for ordinary users to see, and the rest of the app
// already hides other people's things the same way.
func (h *handlers) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.admins.Allows(r) {
			h.log.Warn("admin: refused", "path", r.URL.Path, "user", userID(r))
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

// adminRunner owns the one backfill run the web app will do at a time.
//
// A run walks every book and pauses between lookups, so it far outlives the
// request that starts it: the request starts it and returns, and the page
// polls for how it is going. The state is in memory only — if the machine
// is replaced mid-run the run is gone, and what it had already written
// stays written, which is safe because every write is idempotent.
type adminRunner struct {
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc

	started  time.Time
	finished time.Time
	opts     backfill.Options
	progress backfill.Result
	err      error
	stopped  bool
}

// adminRunStatus is the snapshot the page is rendered from.
type adminRunStatus struct {
	Running  bool
	Ran      bool
	Stopped  bool
	DryRun   bool
	All      bool
	Elapsed  string
	Error    string
	Result   backfill.Result
	Fields   []adminField
	Progress int // percent of the candidates looked up
}

// adminField is one "this many rows gained this field" line, sorted so the
// page doesn't reshuffle between polls.
type adminField struct {
	Name  string
	Count int
}

// start begins a run unless one is already going. It reports whether it
// started one.
func (a *adminRunner) start(run func(context.Context, backfill.Options) (*backfill.Result, error), opts backfill.Options) bool {
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(context.Background()))
	a.running, a.cancel = true, cancel
	a.started, a.finished = time.Now(), time.Time{}
	a.opts, a.err, a.stopped = opts, nil, false
	a.progress = backfill.Result{}
	a.mu.Unlock()

	opts.Progress = a.record
	go func() {
		defer cancel()
		res, err := run(ctx, opts)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.running = false
		a.finished = time.Now()
		a.err = err
		a.stopped = ctx.Err() != nil
		if res != nil {
			a.progress = *res
		}
	}()
	return true
}

// record is backfill's progress callback.
func (a *adminRunner) record(res backfill.Result) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.progress = res
}

// stop asks a running walk to wind up. The books already written stay
// written.
func (a *adminRunner) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

// status is the snapshot the template renders.
func (a *adminRunner) status() adminRunStatus {
	a.mu.Lock()
	defer a.mu.Unlock()

	st := adminRunStatus{
		Running: a.running,
		Ran:     !a.started.IsZero(),
		Stopped: a.stopped,
		DryRun:  a.opts.DryRun,
		All:     a.opts.All,
		Result:  a.progress,
	}
	if a.err != nil && !a.stopped {
		st.Error = a.err.Error()
	}
	if st.Ran {
		end := a.finished
		if a.running {
			end = time.Now()
		}
		st.Elapsed = end.Sub(a.started).Round(time.Second).String()
	}
	if a.progress.Candidates > 0 {
		st.Progress = min(100, a.progress.LookedUp*100/a.progress.Candidates)
	}
	for name, n := range a.progress.Fields {
		st.Fields = append(st.Fields, adminField{Name: name, Count: n})
	}
	sortFields(st.Fields)
	return st
}

// adminPage renders /admin.
func (h *handlers) adminPage(w http.ResponseWriter, r *http.Request) {
	h.render.Page(w, r, "admin", h.runner.status())
}

// adminBackfill backs POST /admin/backfill: it starts a run and answers
// with the status partial the page then polls.
func (h *handlers) adminBackfill(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.render.Partial(w, "admin-run", h.runner.status())
		return
	}
	opts := backfill.Options{
		DryRun: r.FormValue("dry_run") != "",
		All:    r.FormValue("all") != "",
		Delay:  adminDelay(r.FormValue("delay_ms")),
	}
	if n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("limit"))); err == nil && n > 0 {
		opts.Limit = n
	}

	started := h.runner.start(func(ctx context.Context, o backfill.Options) (*backfill.Result, error) {
		return backfill.Run(ctx, h.shelf, h.lookup, h.shelf, h.log.With("job", "backfill"), o)
	}, opts)
	if started {
		h.log.Info("admin: backfill started", "by", userID(r),
			"dry_run", opts.DryRun, "all", opts.All, "limit", opts.Limit, "delay", opts.Delay)
	}
	h.render.Partial(w, "admin-run", h.runner.status())
}

// adminBackfillStop backs POST /admin/backfill/stop.
func (h *handlers) adminBackfillStop(w http.ResponseWriter, r *http.Request) {
	h.runner.stop()
	h.log.Info("admin: backfill stop asked for", "by", userID(r))
	h.render.Partial(w, "admin-run", h.runner.status())
}

// adminBackfillStatus backs GET /admin/backfill, which the page polls while
// a run is going.
func (h *handlers) adminBackfillStatus(w http.ResponseWriter, r *http.Request) {
	h.render.Partial(w, "admin-run", h.runner.status())
}

// adminDelayBounds keeps the pause between lookups somewhere sensible: a
// run that hammers nine providers as fast as the database hands over ISBNs
// is rude, and one that waits a minute a book never finishes.
const (
	minAdminDelay     = 100 * time.Millisecond
	maxAdminDelay     = 10 * time.Second
	defaultAdminDelay = time.Second
)

func adminDelay(ms string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(ms))
	if err != nil {
		return defaultAdminDelay
	}
	return min(max(time.Duration(n)*time.Millisecond, minAdminDelay), maxAdminDelay)
}
