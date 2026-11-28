package gtfs

import "time"

// EmptyKind classifies why a stop has nothing to show.
type EmptyKind int

const (
	// EmptyGap: the stop has service today, just nothing catchable in the
	// window (a timetable gap, or everything is inside the walking cutoff).
	EmptyGap EmptyKind = iota
	// EmptyNoServiceToday: nothing is timetabled at this stop for today's
	// service day at all. This is how planned closures (engineering works,
	// e.g. a weekend DART shutdown) appear: the operator removes the trips
	// from the published timetable, so the static feed already knows.
	EmptyNoServiceToday
	// EmptyFinished: there was service today, but none remains.
	EmptyFinished
	// EmptyAllCancelled: trips are timetabled in the window, but the realtime
	// feed has cancelled every one of them (an unplanned disruption).
	EmptyAllCancelled
)

// EmptyReason is the result of ExplainEmpty.
type EmptyReason struct {
	Kind EmptyKind
	// Next is the next catchable, non-cancelled scheduled arrival within
	// explainHorizonDays, or zero if none.
	Next time.Time
}

// explainHorizonDays bounds the forward search for the next service. A week
// covers any weekend or holiday closure; the static feed rarely extends much
// further anyway.
const explainHorizonDays = 8

// cancelRelevance limits how far ahead a realtime cancellation is trusted.
// Cancellations are keyed by trip ID, and a timetabled trip ID recurs on every
// day its service runs, so a cancellation seen today must not wipe out the
// same trip next Monday.
const cancelRelevance = 12 * time.Hour

// ExplainEmpty works out why QueryArrivals returned nothing for stopNumber,
// using the same route filter, lookahead (maxMinutes) and walking cutoff
// (minMinutes). It answers from data the board already holds — the static
// timetable and the realtime cancellations — with no extra network calls.
//
// It scans every stop time for the stop across ~9 service days, which is far
// heavier than QueryArrivals' hour-bucket scan, so callers must only invoke
// it for empty sections and should cache the result (main.go recomputes at
// most once a minute or once per poll).
func ExplainEmpty(db *StaticDB, live *LiveStore, stopNumber string, now time.Time,
	maxMinutes, minMinutes int, routeFilter map[string]bool) EmptyReason {

	snap := live.snapshot()
	earliest := now.Add(time.Duration(minMinutes) * time.Minute)
	windowEnd := now.Add(time.Duration(maxMinutes) * time.Minute)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	var (
		scheduledToday int // any time on today's service day
		remainingToday int // today's service day, still catchable
		inWindow       int // timetabled, catchable, inside the lookahead
		cancelledInWin int
		next           time.Time
	)

	for _, bucket := range db.StopTimes[stopNumber] {
		for _, st := range bucket {
			trip, ok := db.Trips[st.TripID]
			if !ok {
				continue
			}
			if len(routeFilter) > 0 && !routeFilter[trip.RouteShort] {
				continue
			}
			// Service-day semantics: a stop time belongs to the service day
			// whose calendar entry is active, at midnight + ArrivalSecs (which
			// may exceed 24h for after-midnight running). Starting at -1 picks
			// up yesterday's late-running trips that arrive today.
			for d := -1; d < explainHorizonDays; d++ {
				day := today.AddDate(0, 0, d)
				if !IsServiceActive(db, trip.ServiceID, day) {
					continue
				}
				at := day.Add(time.Duration(st.ArrivalSecs) * time.Second)
				if d == 0 {
					scheduledToday++
				}
				if at.Before(earliest) {
					continue
				}
				cancelled := false
				if at.Sub(now) < cancelRelevance {
					if t, ok := snap.cancels[st.TripID]; ok && snap.now.Sub(t) < 24*time.Hour {
						cancelled = true
					}
				}
				if d == 0 {
					remainingToday++
				}
				if !at.After(windowEnd) {
					inWindow++
					if cancelled {
						cancelledInWin++
					}
				}
				if !cancelled && (next.IsZero() || at.Before(next)) {
					next = at
				}
			}
		}
	}

	r := EmptyReason{Next: next}
	switch {
	case scheduledToday == 0:
		r.Kind = EmptyNoServiceToday
	case inWindow > 0 && cancelledInWin == inWindow:
		r.Kind = EmptyAllCancelled
	case remainingToday == 0:
		r.Kind = EmptyFinished
	default:
		r.Kind = EmptyGap
	}
	return r
}
