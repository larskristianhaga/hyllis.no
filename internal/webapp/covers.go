package webapp

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/larskristianhaga/hyllis.no/internal/api"
)

// Cover relaying. Every <img> on the site points at /covers?url=... on our
// own origin instead of at the bookshop that hosts the image, so a reader
// looking at their own shelf doesn't announce the time and the title to
// Google, ARK, Norli and six others. The web app makes no external call
// itself — it asks the lookup API, which owns all outbound traffic.
const (
	// coverMaxAge is how long a browser may reuse a relayed cover. A
	// provider's cover URL names one image, so this can be long.
	coverMaxAge = 30 * 24 * time.Hour
	// coverRetryAfter is how long the placeholder shown in place of a
	// cover we couldn't fetch is reused. Short, because the next attempt
	// may well succeed.
	coverRetryAfter = 10 * time.Minute
	// coverTimeout bounds one relay. A page of cards fires a couple of
	// dozen of these, so a stuck provider must not hold a request open.
	coverTimeout = 15 * time.Second
)

// placeholderCover stands in whenever a cover cannot be fetched: a plain
// panel in the same tone the CSS uses for a book with no cover at all, so
// a failed image looks like a missing one rather than a broken one.
const placeholderCover = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 160" width="120" height="160" role="img" aria-label="Omslag mangler"><rect width="120" height="160" rx="8" fill="#efe7db"/><rect x="26" y="44" width="68" height="72" rx="4" fill="none" stroke="#c9ad8d" stroke-width="3"/><path d="M60 44v72" stroke="#c9ad8d" stroke-width="3"/></svg>`

// cover relays one book cover image. The URL to fetch arrives as the "url"
// query parameter; it is a provider URL that came from a lookup, and what
// is safe to fetch is decided by the API (internal/cover), never here.
//
// It never fails visibly: anything that goes wrong answers with the
// placeholder, because the alternative is a broken-image icon in the
// middle of someone's bookshelf.
func (h *handlers) cover(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("url")
	if raw == "" || h.lookup == nil {
		h.writePlaceholder(w)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), coverTimeout)
	defer cancel()

	img, err := h.lookup.Cover(ctx, raw)
	if err != nil {
		// A missing or refused cover is ordinary; only a real failure is
		// worth a log line.
		if !api.IsCode(err, api.CodeNotFound) && !api.IsCode(err, api.CodeInvalidURL) {
			h.log.Warn("cover relay failed", "error", err)
		}
		h.writePlaceholder(w)
		return
	}

	hdr := w.Header()
	hdr.Set("Content-Type", img.ContentType)
	hdr.Set("Content-Length", strconv.Itoa(len(img.Data)))
	hdr.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(coverMaxAge.Seconds())))
	_, _ = w.Write(img.Data)
}

func (h *handlers) writePlaceholder(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Set("Content-Type", "image/svg+xml")
	hdr.Set("Content-Length", strconv.Itoa(len(placeholderCover)))
	hdr.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(coverRetryAfter.Seconds())))
	_, _ = w.Write([]byte(placeholderCover))
}
