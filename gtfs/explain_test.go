package gtfs

import (
	"testing"
	"time"
)

// explainDB models the 2026-11-28 DART weekend closure: the stop has a
// weekday-only service (trips at 08:00 and 14:00) and nothing at weekends,
// plus a bus route "4" trip that runs daily and is used to exercise the
// route filter.
func explainDB() *StaticDB {
	db := &StaticDB{
		StopTimes:  make(map[string]map[int][]StopTime),
		Trips:      make(map[string]Trip),
		Services:   make(map[string]Service),
		Exceptions: make(map[string]int),
		SchemaVer:  schemaVer,
	}
	db.Services["wk"] = Service{
		StartDate: mustDate("2026-11-01"),
		EndDate:   mustDate("2026-12-31"),
		Days:      [7]bool{true, true, true, true, true, false, false},
	}
	db.Services["daily"] = Service{
		StartDate: mustDate("2026-11-01"),
		EndDate:   mustDate("2026-12-31"),
		Days:      [7]bool{true, true, true, true, true, true, true},
	}
	db.Trips["am"] = Trip{RouteShort: "DART", ServiceID: "wk", Headsign: "Bray"}
	db.Trips["pm"] = Trip{RouteShort: "DART", ServiceID: "wk", Headsign: "Howth"}
	db.Trips["bus"] = Trip{RouteShort: "4", ServiceID: "daily", Headsign: "Town"}
	addStopTime(db, "999126", StopTime{TripID: "am", ArrivalSecs: 8 * 3600})
	addStopTime(db, "999126", StopTime{TripID: "pm", ArrivalSecs: 14 * 3600})
	addStopTime(db, "999126", StopTime{TripID: "bus", ArrivalSecs: 12 * 3600})
	return db
}

var dartOnly = map[string]bool{"DART": true}

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestExplainEmpty(t *testing.T) {
	cases := []struct {
		name     string
		now      string
		walk     int
		cancel   []string
		filter   map[string]bool
		wantKind EmptyKind
		wantNext string // "" = zero
	}{
		{"weekend closure", "2026-11-28 10:00", 0, nil, dartOnly, EmptyNoServiceToday, "2026-11-30 08:00"},
		{"after last train", "2026-11-27 15:00", 0, nil, dartOnly, EmptyFinished, "2026-11-30 08:00"},
		{"gap before afternoon", "2026-11-27 10:00", 0, nil, dartOnly, EmptyGap, "2026-11-27 14:00"},
		{"walking cutoff hides it", "2026-11-27 13:55", 10, nil, dartOnly, EmptyFinished, "2026-11-30 08:00"},
		{"all in window cancelled", "2026-11-27 07:30", 0, []string{"am"}, dartOnly, EmptyAllCancelled, "2026-11-27 14:00"},
		// A cancellation seen today must not suppress the same trip ID days later.
		{"stale cancellation ignored", "2026-11-28 10:00", 0, []string{"am"}, dartOnly, EmptyNoServiceToday, "2026-11-30 08:00"},
		// Without the filter the daily bus means the stop had service today
		// (now finished), rather than none at all.
		{"route filter respected", "2026-11-28 13:00", 0, nil, nil, EmptyFinished, "2026-11-29 12:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := at(c.now)
			ls := withClock(NewLiveStore(), now)
			for _, id := range c.cancel {
				ls.Cancellations[id] = now
			}
			r := ExplainEmpty(explainDB(), ls, "999126", now, 90, c.walk, c.filter)
			if r.Kind != c.wantKind {
				t.Errorf("Kind = %d, want %d", r.Kind, c.wantKind)
			}
			var want time.Time
			if c.wantNext != "" {
				want = at(c.wantNext)
			}
			if !r.Next.Equal(want) {
				t.Errorf("Next = %v, want %v", r.Next, want)
			}
		})
	}
}

func TestExplainEmptyNothingInHorizon(t *testing.T) {
	db := explainDB()
	// Close the weekday service for good from today.
	db.Services["wk"] = Service{StartDate: mustDate("2026-11-01"), EndDate: mustDate("2026-11-27"),
		Days: [7]bool{true, true, true, true, true, false, false}}
	now := at("2026-11-28 10:00")
	r := ExplainEmpty(db, withClock(NewLiveStore(), now), "999126", now, 90, 0, dartOnly)
	if r.Kind != EmptyNoServiceToday || !r.Next.IsZero() {
		t.Errorf("got %+v, want NoServiceToday with zero Next", r)
	}
}

func TestExplainEmptyCalendarException(t *testing.T) {
	db := explainDB()
	// A planned closure expressed as a calendar_dates removal on a weekday.
	db.Exceptions["wk:20261127"] = 2
	now := at("2026-11-27 07:00")
	r := ExplainEmpty(db, withClock(NewLiveStore(), now), "999126", now, 90, 0, dartOnly)
	if r.Kind != EmptyNoServiceToday || !r.Next.Equal(at("2026-11-30 08:00")) {
		t.Errorf("got %+v", r)
	}
}
