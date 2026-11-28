package display

import (
	"time"

	"tfi-display/gtfs"
)

// EmptyText turns an EmptyReason into the two lines shown in an empty
// section: a title replacing "No departures", and a detail line (usually the
// next scheduled service). It allocates, so callers on the render path should
// cache the result — main.go recomputes it at most once a minute.
func EmptyText(r gtfs.EmptyReason, now time.Time) (title, detail string) {
	switch r.Kind {
	case gtfs.EmptyNoServiceToday:
		title = "No services scheduled today"
	case gtfs.EmptyAllCancelled:
		title = "Services cancelled"
	case gtfs.EmptyFinished:
		title = "No more services today"
	default:
		title = "No departures"
	}
	if r.Next.IsZero() {
		if r.Kind == gtfs.EmptyNoServiceToday {
			detail = "None scheduled in the next week"
		}
		return title, detail
	}
	return title, "Next: " + whenLabel(r.Next, now)
}

// whenLabel formats t relative to now: "14:32" today, "Tomorrow 05:48",
// otherwise "Mon 05:48" (the search horizon is about a week, so a weekday is
// unambiguous).
func whenLabel(t, now time.Time) string {
	t = t.In(now.Location())
	clock := t.Format("15:04")
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	if ty == ny && tm == nm && td == nd {
		return clock
	}
	tomorrow := now.AddDate(0, 0, 1)
	if y, m, d := tomorrow.Date(); ty == y && tm == m && td == d {
		return "Tomorrow " + clock
	}
	return t.Format("Mon") + " " + clock
}
