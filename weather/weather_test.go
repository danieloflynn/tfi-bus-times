package weather

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The fixture is a trimmed capture of a real Met Éireann response (Dublin,
// 2026-11-28): Cloud for 09–13Z, Drizzle 13–14Z (38 %), LightRain 14–15Z (56 %).
func TestParseFixture(t *testing.T) {
	f, err := os.Open("testdata/forecast.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	now := mustTime(t, "2026-11-28T09:20:00Z")
	sum, err := Parse(f, now)
	if err != nil {
		t.Fatal(err)
	}
	if sum.TempC != 8.7 {
		t.Errorf("TempC = %v, want 8.7 (instant closest to now)", sum.TempC)
	}
	if sum.Condition != "Cloudy" {
		t.Errorf("Condition = %q, want Cloudy (interval covering now)", sum.Condition)
	}
	// Intervals overlapping [09:20, 12:20): 09–10 20.1, 10–11 18.9, 11–12 26.1, 12–13 23.4.
	if sum.RainChance != 26 {
		t.Errorf("RainChance = %d, want 26", sum.RainChance)
	}
	if got, want := sum.Label(), "9°C Cloudy"; got != want {
		t.Errorf("Label = %q, want %q (26%% is below the show threshold)", got, want)
	}
}

func TestParseLaterPicksUpRain(t *testing.T) {
	f, err := os.Open("testdata/forecast.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum, err := Parse(f, mustTime(t, "2026-11-28T13:10:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sum.Label(), "9°C Drizzle · Rain 56%"; got != want {
		t.Errorf("Label = %q, want %q", got, want)
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Parse(strings.NewReader("<not xml"), time.Now()); err == nil {
		t.Error("want error for malformed XML")
	}
	empty := `<weatherdata><product></product></weatherdata>`
	if _, err := Parse(strings.NewReader(empty), time.Now()); err == nil {
		t.Error("want error when no temperature present")
	}
}

func TestCondition(t *testing.T) {
	cases := map[string]string{
		"Sun":                 "Clear",
		"Dark_Sun":            "Clear",
		"LightCloud":          "Fair",
		"PartlyCloud":         "Partly cloudy",
		"Dark_PartlyCloud":    "Partly cloudy",
		"Cloud":               "Cloudy",
		"Fog":                 "Fog",
		"Drizzle":             "Drizzle",
		"DrizzleSun":          "Drizzle",
		"LightRain":           "Light rain",
		"LightRainSun":        "Light showers",
		"Rain":                "Rain",
		"RainSun":             "Showers",
		"RainThunder":         "Thunder",
		"LightRainThunderSun": "Thunder",
		"LightSleetSun":       "Sleet",
		"LightSnow":           "Light snow",
		"HeavySnowSun":        "Snow",
		"FreezingRain":        "Freezing rain",
	}
	for id, want := range cases {
		if got := Condition(id); got != want {
			t.Errorf("Condition(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestLabelRoundingAndNegative(t *testing.T) {
	if got := (Summary{TempC: -0.4, Condition: "Fog"}).Label(); got != "0°C Fog" {
		t.Errorf("got %q, want 0°C Fog", got)
	}
	if got := (Summary{TempC: -2.6, Condition: "Snow", RainChance: 30}).Label(); got != "-3°C Snow · Rain 30%" {
		t.Errorf("got %q", got)
	}
}

func TestStoreAge(t *testing.T) {
	var nilStore *Store
	if nilStore.Label(time.Now()) != "" {
		t.Error("nil store must return empty label")
	}
	var s Store
	now := time.Now()
	if s.Label(now) != "" {
		t.Error("empty store must return empty label")
	}
	s.Set(Summary{TempC: 10, Condition: "Fair", Fetched: now})
	if s.Label(now.Add(time.Hour)) != "10°C Fair" {
		t.Error("fresh label not returned")
	}
	if s.Label(now.Add(MaxAge+time.Minute)) != "" {
		t.Error("label older than MaxAge must be hidden")
	}
}

func TestFetch(t *testing.T) {
	body, err := os.ReadFile("testdata/forecast.xml")
	if err != nil {
		t.Fatal(err)
	}
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Write(body)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Latitude: 53.32, Longitude: -6.21, HTTP: srv.Client()}
	sum, err := c.Fetch(context.Background(), mustTime(t, "2026-11-28T09:20:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "lat=53.3200;long=-6.2100" {
		t.Errorf("query = %q", gotQuery)
	}
	if sum.Condition != "Cloudy" {
		t.Errorf("Condition = %q", sum.Condition)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	c.URL, c.HTTP = bad.URL, bad.Client()
	if _, err := c.Fetch(context.Background(), time.Now()); err == nil {
		t.Error("want error on HTTP 503")
	}
}
