package webapp

import (
	"sync"
	"time"

	// tzdata embeds the IANA time zone database in the binary: the
	// distroless final image carries no /usr/share/zoneinfo, so without it
	// LoadLocation("Europe/Oslo") fails in production.
	_ "time/tzdata"
)

// localTime is the time zone the site's visitors live in. Clock- and
// calendar-based copy (the front page greeting, see internal/quip) reads
// wrong in UTC: 23:30 in Oslo is "late night reading", not mid-evening.
var localTime = sync.OnceValue(func() *time.Location {
	loc, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		return time.UTC
	}
	return loc
})

// now is the current time in the visitors' time zone.
func now() time.Time { return time.Now().In(localTime()) }
