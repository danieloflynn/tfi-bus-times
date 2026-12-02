package gtfs

import (
	"strconv"
	"time"
)

// Fallback matching of realtime trips by route, direction and start time.
//
// Why: TFI's live feed and its published static ZIP version each operator's
// trip IDs (the "6070_" in "6070_12345"). When an operator moves to a new
// timetable version, the live feed can switch to the new IDs days before the
// static ZIP does. Until then no live update for that operator matches a trip
// in StaticDB, and every one of its departures silently shows its scheduled
// time. Seen in Dec 2026: Dublin Bus (6086 live vs 6070 static) and Irish Rail
// (6083 vs 6072) — 0 of ~1,500 trips matched, while a route + direction +
// start-time match found exactly one trip for 98% of them, with every
// stop_sequence→stop_id pair agreeing.
//
// GTFS-RT TripDescriptor carries route_id, direction_id, start_time and
// start_date alongside trip_id precisely so a trip can be identified without
// its ID; this uses them only when the trip_id lookup has already failed.

// appendTripStartKey appends the TripsByStart key for a trip: route_id, NUL,
// direction_id, NUL, first-stop departure in seconds since service-day
// midnight. Generic over string/[]byte so the static build and the realtime
// decoder produce byte-identical keys, and the decoder can build its key in a
// stack buffer without allocating.
func appendTripStartKey[S string | []byte](b []byte, routeID, dir S, startSecs int) []byte {
	b = append(b, routeID...)
	b = append(b, 0)
	b = append(b, dir...)
	b = append(b, 0)
	return strconv.AppendInt(b, int64(startSecs), 10)
}

// matchTripByStart returns the static trip ID for a realtime trip described by
// route_id, direction_id, start_time ("HH:MM:SS", hours may exceed 23) and
// start_date ("YYYYMMDD"). It succeeds only when exactly one indexed trip with
// that route, direction and start runs on start_date — an ambiguous match is
// refused, since applying one trip's delays to another would show a wrong
// time, which is worse than showing the scheduled one. Allocation-free.
func matchTripByStart(db *StaticDB, routeID, dir, startTime, startDate []byte) (string, bool) {
	if len(db.TripsByStart) == 0 || len(routeID) == 0 {
		return "", false
	}
	secs, ok := parseClockBytes(startTime)
	if !ok {
		return "", false
	}
	date, ok := parseDateBytes(startDate)
	if !ok {
		return "", false
	}
	var kb [128]byte
	cands := db.TripsByStart[string(appendTripStartKey(kb[:0], routeID, dir, secs))]
	var match string
	for _, id := range cands {
		if !IsServiceActive(db, db.Trips[id].ServiceID, date) {
			continue
		}
		if match != "" {
			return "", false // ambiguous
		}
		match = id
	}
	return match, match != ""
}

// parseClockBytes parses "HH:MM:SS" (or "H:MM:SS"; hours may exceed 23) into
// seconds without allocating.
func parseClockBytes(b []byte) (int, bool) {
	var fields [3]int
	f, digits := 0, 0
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			fields[f] = fields[f]*10 + int(c-'0')
			digits++
			if digits > 3 {
				return 0, false
			}
		case c == ':' && digits > 0 && f < 2:
			f++
			digits = 0
		default:
			return 0, false
		}
	}
	if f != 2 || digits == 0 || fields[1] > 59 || fields[2] > 59 {
		return 0, false
	}
	return fields[0]*3600 + fields[1]*60 + fields[2], true
}

// parseDateBytes parses "YYYYMMDD" into a time at noon UTC on that date (only
// the calendar date matters to IsServiceActive) without allocating.
func parseDateBytes(b []byte) (time.Time, bool) {
	if len(b) != 8 {
		return time.Time{}, false
	}
	n := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
		n = n*10 + int(c-'0')
	}
	y, m, d := n/10000, (n/100)%100, n%100
	if m < 1 || m > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	return time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.UTC), true
}
