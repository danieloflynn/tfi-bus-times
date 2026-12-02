package gtfs

import (
	"path/filepath"
	"testing"
	"time"

	gtfsrt "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

// Tests for matching realtime trips by route/direction/start time when the
// live feed's trip IDs have moved ahead of the static timetable (tripmatch.go).

// tripMatchFiles is a small network: stop 5001 is watched; 5000 is each trip's
// unwatched origin, so the index must take the start from a row the stop
// filter otherwise discards.
//
//	OLD_WK  R1 dir 0 10:00  weekdays  ┐ same key, told apart by service day
//	OLD_WE  R1 dir 0 10:00  weekends  ┘
//	OLD_D1  R1 dir 1 10:00  weekdays
//	AMB_A   R2 dir 0 11:00  weekdays  ┐ same key, same service day: ambiguous
//	AMB_B   R2 dir 0 11:00  weekdays  ┘
func tripMatchFiles() map[string]string {
	return map[string]string{
		"stops.txt": "stop_id,stop_code,stop_name\n" +
			"5000,5000,Origin\n" +
			"5001,5001,Watched\n",
		"routes.txt": "route_id,route_short_name\nR1,1\nR2,2\n",
		"trips.txt": "trip_id,route_id,service_id,trip_headsign,direction_id\n" +
			"AMB_A,R2,WK,Amb,0\n" +
			"AMB_B,R2,WK,Amb,0\n" +
			"OLD_D1,R1,WK,Inbound,1\n" +
			"OLD_WE,R1,WE,Outbound,0\n" +
			"OLD_WK,R1,WK,Outbound,0\n",
		// Grouped and sorted by trip_id, as TFI's file is.
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
			"AMB_A,11:00:00,11:00:00,5000,1\n" +
			"AMB_A,11:10:00,11:10:00,5001,2\n" +
			"AMB_B,11:00:00,11:00:00,5000,1\n" +
			"AMB_B,11:12:00,11:12:00,5001,2\n" +
			"OLD_D1,10:00:00,10:00:00,5000,1\n" +
			"OLD_D1,10:20:00,10:20:00,5001,2\n" +
			"OLD_WE,10:00:00,10:00:00,5000,1\n" +
			"OLD_WE,10:10:00,10:10:00,5001,2\n" +
			"OLD_WK,10:00:00,10:00:00,5000,1\n" +
			"OLD_WK,10:10:00,10:10:00,5001,2\n",
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
			"WK,1,1,1,1,1,0,0,20260101,20271231\n" +
			"WE,0,0,0,0,0,1,1,20260101,20271231\n",
		"calendar_dates.txt": "service_id,date,exception_type\n",
	}
}

func tripMatchDB(t *testing.T, files map[string]string) *StaticDB {
	t.Helper()
	db, err := BuildFromZIPFile(staticPipeZIPFile(t, t.TempDir(), files), []string{"5001"})
	if err != nil {
		t.Fatalf("BuildFromZIPFile: %v", err)
	}
	return db
}

func tripStartKey(route, dir string, secs int) string {
	return string(appendTripStartKey(nil, route, dir, secs))
}

func TestTripsByStart_IndexUsesOriginDeparture(t *testing.T) {
	db := tripMatchDB(t, tripMatchFiles())
	got := db.TripsByStart[tripStartKey("R1", "0", 10*3600)]
	if len(got) != 2 || got[0] != "OLD_WE" || got[1] != "OLD_WK" {
		t.Errorf("R1/0/10:00 = %v, want [OLD_WE OLD_WK] (start is the unwatched origin's departure)", got)
	}
	if got := db.TripsByStart[tripStartKey("R1", "1", 10*3600)]; len(got) != 1 || got[0] != "OLD_D1" {
		t.Errorf("R1/1/10:00 = %v, want [OLD_D1]", got)
	}
	// 10:10 is the watched stop's time, not the trip's start.
	if got := db.TripsByStart[tripStartKey("R1", "0", 10*3600+600)]; got != nil {
		t.Errorf("indexed by the watched stop's time: %v", got)
	}
}

// A trip_id that sorts before its predecessor means stop_times.txt isn't
// grouped by trip, so starts can't be trusted and the index must be dropped.
func TestTripsByStart_DisabledWhenStopTimesUngrouped(t *testing.T) {
	files := tripMatchFiles()
	files["stop_times.txt"] = "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
		"OLD_WK,10:10:00,10:10:00,5001,2\n" +
		"AMB_A,11:00:00,11:00:00,5000,1\n" +
		"OLD_WK,10:00:00,10:00:00,5000,1\n"
	db := tripMatchDB(t, files)
	if db.TripsByStart != nil {
		t.Errorf("TripsByStart = %v, want nil for ungrouped stop_times", db.TripsByStart)
	}
	if _, ok := db.Trips["OLD_WK"]; !ok {
		t.Error("the rest of the build must be unaffected")
	}
}

func TestTripsByStart_SurvivesGobRoundTrip(t *testing.T) {
	db := tripMatchDB(t, tripMatchFiles())
	path := filepath.Join(t.TempDir(), "static_cache.gob")
	if err := saveGob(path, db); err != nil {
		t.Fatal(err)
	}
	got, err := loadGob(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.TripsByStart) != len(db.TripsByStart) || len(got.TripsByStart[tripStartKey("R1", "0", 36000)]) != 2 {
		t.Errorf("TripsByStart lost in gob round trip: %v", got.TripsByStart)
	}
}

func TestMatchTripByStart(t *testing.T) {
	db := tripMatchDB(t, tripMatchFiles())
	cases := []struct {
		name, route, dir, start, date string
		want                          string
	}{
		{"weekday service", "R1", "0", "10:00:00", "20261202", "OLD_WK"},
		{"weekend service on same key", "R1", "0", "10:00:00", "20261205", "OLD_WE"},
		{"other direction", "R1", "1", "10:00:00", "20261202", "OLD_D1"},
		{"no service that day", "R1", "1", "10:00:00", "20261205", ""},
		{"wrong start", "R1", "0", "10:01:00", "20261202", ""},
		{"missing direction", "R1", "", "10:00:00", "20261202", ""},
		{"unknown route", "R9", "0", "10:00:00", "20261202", ""},
		{"ambiguous refused", "R2", "0", "11:00:00", "20261202", ""},
		{"bad start_time", "R1", "0", "10:00", "20261202", ""},
		{"bad start_date", "R1", "0", "10:00:00", "2026-12-02", ""},
	}
	for _, c := range cases {
		got, ok := matchTripByStart(db, []byte(c.route), []byte(c.dir), []byte(c.start), []byte(c.date))
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: got (%q, %v), want %q", c.name, got, ok, c.want)
		}
	}
}

func TestMatchTripByStart_NoAllocs(t *testing.T) {
	db := tripMatchDB(t, tripMatchFiles())
	route, dir, start, date := []byte("R1"), []byte("0"), []byte("10:00:00"), []byte("20261202")
	if n := testing.AllocsPerRun(100, func() {
		matchTripByStart(db, route, dir, start, date)
	}); n != 0 {
		t.Errorf("matchTripByStart allocates %.0f times per call, want 0 (it runs for every unknown trip each poll)", n)
	}
}

func TestParseClockAndDateBytes(t *testing.T) {
	clock := map[string]int{"10:00:00": 36000, "7:05:09": 25509, "25:30:00": 91800}
	for in, want := range clock {
		if got, ok := parseClockBytes([]byte(in)); !ok || got != want {
			t.Errorf("parseClockBytes(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "10:00", "10:60:00", "10:00:61", "10:00:00:00", "aa:00:00", "10::00", "1000:00:00"} {
		if _, ok := parseClockBytes([]byte(in)); ok {
			t.Errorf("parseClockBytes(%q) accepted", in)
		}
	}
	if d, ok := parseDateBytes([]byte("20261202")); !ok || d.Year() != 2026 || d.Month() != time.December || d.Day() != 2 {
		t.Errorf("parseDateBytes(20261202) = %v, %v", d, ok)
	}
	for _, in := range []string{"", "2026122", "2026-12-02", "20261302", "20261200"} {
		if _, ok := parseDateBytes([]byte(in)); ok {
			t.Errorf("parseDateBytes(%q) accepted", in)
		}
	}
}

// tripMatchFeed builds a feed with one TripUpdate carrying a trip_id the static
// data doesn't know, plus route/direction/start for the fallback.
func tripMatchFeed(t *testing.T, rel gtfsrt.TripDescriptor_ScheduleRelationship, dir *uint32, delay int32) []byte {
	t.Helper()
	stopRel := gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED
	tu := &gtfsrt.TripUpdate{
		Trip: &gtfsrt.TripDescriptor{
			TripId:               ptrString("NEW_123"),
			RouteId:              ptrString("R1"),
			DirectionId:          dir,
			StartTime:            ptrString("10:00:00"),
			StartDate:            ptrString("20261202"),
			ScheduleRelationship: &rel,
		},
	}
	if rel != gtfsrt.TripDescriptor_CANCELED {
		tu.StopTimeUpdate = []*gtfsrt.TripUpdate_StopTimeUpdate{{
			StopSequence:         ptrUint32(2),
			StopId:               ptrString("5001"),
			Arrival:              &gtfsrt.TripUpdate_StopTimeEvent{Delay: &delay},
			ScheduleRelationship: &stopRel,
		}}
	}
	data, err := proto.Marshal(&gtfsrt.FeedMessage{
		Header: &gtfsrt.FeedHeader{GtfsRealtimeVersion: ptrString("2.0"), Timestamp: ptrUint64(1796032800)},
		Entity: []*gtfsrt.FeedEntity{{Id: ptrString("e1"), TripUpdate: tu}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRTParse_UnknownTripMatchedByStart(t *testing.T) {
	poller := NewPoller("", "test", NewDB(tripMatchDB(t, tripMatchFiles())))
	if err := poller.parse(tripMatchFeed(t, gtfsrt.TripDescriptor_SCHEDULED, ptrUint32(0), 180)); err != nil {
		t.Fatal(err)
	}
	sd, ok := poller.Store().GetDelay("OLD_WK", 2)
	if !ok || sd.DelaySeconds != 180 {
		t.Fatalf("delay for OLD_WK = %+v, %v; want 180 s via route/start match", sd, ok)
	}
	if _, ok := poller.Store().GetDelay("NEW_123", 2); ok {
		t.Error("delay stored under the live trip_id, which QueryArrivals never looks up")
	}
	if !poller.matchingByStart {
		t.Error("matchingByStart not set")
	}

	// The next feed matches by ID again → state clears.
	if err := poller.parse(rtParseEmptyFeed(t, 1796032860)); err != nil {
		t.Fatal(err)
	}
	if poller.matchingByStart {
		t.Error("matchingByStart still set after a feed with no start-time matches")
	}
}

func TestRTParse_UnknownCancellationMatchedByStart(t *testing.T) {
	poller := NewPoller("", "test", NewDB(tripMatchDB(t, tripMatchFiles())))
	if err := poller.parse(tripMatchFeed(t, gtfsrt.TripDescriptor_CANCELED, ptrUint32(1), 0)); err != nil {
		t.Fatal(err)
	}
	if _, ok := poller.Store().Cancellations["OLD_D1"]; !ok {
		t.Errorf("cancellation not applied to OLD_D1: %v", poller.Store().Cancellations)
	}
}

// Without direction_id the match is refused rather than guessed.
func TestRTParse_UnknownTripWithoutDirectionIgnored(t *testing.T) {
	poller := NewPoller("", "test", NewDB(tripMatchDB(t, tripMatchFiles())))
	if err := poller.parse(tripMatchFeed(t, gtfsrt.TripDescriptor_SCHEDULED, nil, 180)); err != nil {
		t.Fatal(err)
	}
	if n := len(poller.Store().Delays); n != 0 {
		t.Errorf("stored %d delays for an unmatchable trip", n)
	}
}
