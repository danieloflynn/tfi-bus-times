// Package weather fetches a short current-conditions summary for the board
// header from Met Éireann's open-data point forecast API.
//
// Met Éireann is used because it is Ireland's national service (its HARMONIE
// model is tuned for Irish weather), it needs no API key, and it is free under
// CC BY 4.0 (attribution: "Met Éireann", see README). The response is ~100 KB
// of XML covering ~10 days; the board only needs the next few hours, so a
// fetch every 15 minutes is ample and cheap.
package weather

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// DefaultURL is Met Éireann's locationforecast endpoint. lat/long are appended
// as query parameters (the API separates them with ';', not '&').
const DefaultURL = "https://openaccess.pf.api.met.ie/metno-wdb2ts/locationforecast"

// rainShowThreshold is the precipitation probability (percent) at or above
// which the label adds a rain chance. Below it the extra text is just noise —
// Irish forecasts sit at 10–25 % most of the time.
const rainShowThreshold = 30

// rainLookahead is how far ahead the rain chance looks. It answers "do I need
// a coat for this trip?", so it covers roughly one outing, not the whole day.
const rainLookahead = 3 * time.Hour

// MaxAge is how old the last successful fetch may be before the header stops
// showing it. Showing a morning forecast in the evening would be worse than
// showing nothing.
const MaxAge = 3 * time.Hour

// httpClient is bounded for the same reason as gtfs/httpclient.go: the Pi's
// WiFi silently drops sockets, and an unbounded request would wedge the
// weather goroutine forever (leaving a frozen-but-plausible label up).
var httpClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		// Shorter than the 15-minute fetch interval, so every fetch dials fresh
		// instead of inheriting a keep-alive socket killed by a WiFi drop.
		IdleConnTimeout: 30 * time.Second,
	},
}

// Summary is the header-ready result of one forecast fetch.
type Summary struct {
	TempC      float64
	Condition  string // short human label, e.g. "Cloudy", "Light rain"
	RainChance int    // max precipitation probability (%) over rainLookahead
	Fetched    time.Time
}

// Label formats the summary for the header, e.g. "9°C Cloudy" or
// "9°C Light rain · Rain 60%".
func (s Summary) Label() string {
	// Round half away from zero, and avoid printing "-0°C" for -0.4.
	t := int(math.Round(s.TempC))
	var b strings.Builder
	b.WriteString(strconv.Itoa(t))
	b.WriteString("°C")
	if s.Condition != "" {
		b.WriteByte(' ')
		b.WriteString(s.Condition)
	}
	if s.RainChance >= rainShowThreshold {
		b.WriteString(" · Rain ")
		b.WriteString(strconv.Itoa(s.RainChance))
		b.WriteByte('%')
	}
	return b.String()
}

// Store holds the latest header label for the render loop. The weather
// goroutine writes it; the render loop reads it every frame, so the read is a
// single atomic load with no allocation.
type Store struct {
	v atomic.Pointer[entry]
}

type entry struct {
	label   string
	fetched time.Time
}

// Set records a fresh summary.
func (s *Store) Set(sum Summary) {
	s.v.Store(&entry{label: sum.Label(), fetched: sum.Fetched})
}

// Label returns the label to show at now, or "" when there is none yet or the
// last success is older than MaxAge. Nil-receiver-safe so a board with weather
// disabled can pass a nil *Store.
func (s *Store) Label(now time.Time) string {
	if s == nil {
		return ""
	}
	e := s.v.Load()
	if e == nil || now.Sub(e.fetched) > MaxAge {
		return ""
	}
	return e.label
}

// Client fetches forecasts for one location.
type Client struct {
	URL       string // defaults to DefaultURL
	Latitude  float64
	Longitude float64
	HTTP      *http.Client // defaults to the bounded httpClient; tests may inject
}

// Fetch downloads the forecast and summarises it for now.
func (c *Client) Fetch(ctx context.Context, now time.Time) (Summary, error) {
	base := c.URL
	if base == "" {
		base = DefaultURL
	}
	hc := c.HTTP
	if hc == nil {
		hc = httpClient
	}
	// The API's query syntax is ?lat=..;long=.. (semicolon-separated).
	u := fmt.Sprintf("%s?lat=%.4f;long=%.4f", base, c.Latitude, c.Longitude)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Summary{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Summary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Summary{}, fmt.Errorf("weather: HTTP %d", resp.StatusCode)
	}
	// Cap the read: the real payload is ~100 KB; anything vastly larger is not
	// a forecast and shouldn't be buffered on a 512 MB device.
	return Parse(io.LimitReader(resp.Body, 4<<20), now)
}

// XML shapes — only the fields the summary uses.
type xmlWeather struct {
	Times []xmlTime `xml:"product>time"`
}

type xmlTime struct {
	From     string      `xml:"from,attr"`
	To       string      `xml:"to,attr"`
	Location xmlLocation `xml:"location"`
}

type xmlLocation struct {
	Temperature *struct {
		Value string `xml:"value,attr"`
	} `xml:"temperature"`
	Precipitation *struct {
		Probability string `xml:"probability,attr"`
	} `xml:"precipitation"`
	Symbol *struct {
		ID string `xml:"id,attr"`
	} `xml:"symbol"`
}

// Parse summarises a locationforecast document for now.
//
// The document interleaves two kinds of <time> element: instants (from == to)
// carrying temperature, and one-hour intervals (to = from + 1h) carrying
// precipitation and the weather symbol. The feed starts at the next whole
// hour, so "now" is usually just before the first instant.
func Parse(r io.Reader, now time.Time) (Summary, error) {
	var doc xmlWeather
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return Summary{}, fmt.Errorf("weather: decoding forecast: %w", err)
	}

	sum := Summary{Fetched: now}
	haveTemp := false
	bestTempGap := time.Duration(math.MaxInt64)
	symbolSet := false
	horizon := now.Add(rainLookahead)

	for _, t := range doc.Times {
		from, err1 := time.Parse(time.RFC3339, t.From)
		to, err2 := time.Parse(time.RFC3339, t.To)
		if err1 != nil || err2 != nil {
			continue
		}
		loc := t.Location

		// Temperature: the instant closest to now.
		if from.Equal(to) && loc.Temperature != nil {
			if v, err := strconv.ParseFloat(loc.Temperature.Value, 64); err == nil {
				gap := from.Sub(now)
				if gap < 0 {
					gap = -gap
				}
				if gap < bestTempGap {
					bestTempGap, sum.TempC, haveTemp = gap, v, true
				}
			}
			continue
		}

		// Intervals still relevant: ending after now, starting before the horizon.
		if !to.After(now) || !from.Before(horizon) {
			continue
		}
		// Symbol: the interval covering now, else the first upcoming one.
		if loc.Symbol != nil && !symbolSet {
			sum.Condition = Condition(loc.Symbol.ID)
			symbolSet = true
		}
		if loc.Precipitation != nil {
			if p, err := strconv.ParseFloat(loc.Precipitation.Probability, 64); err == nil {
				if pi := int(math.Round(p)); pi > sum.RainChance {
					sum.RainChance = pi
				}
			}
		}
	}

	if !haveTemp {
		return Summary{}, errors.New("weather: forecast has no temperature")
	}
	return sum, nil
}

// Condition maps a Met Éireann symbol id (the met.no legacy names, e.g.
// "PartlyCloud", "LightRainSun", "Dark_Sun", "RainThunder") to a short label.
//
// The ids are compositional: an optional "Dark_" (night) prefix, a base
// condition, an optional "Thunder", and an optional "Sun" suffix meaning
// "with sunny spells" — i.e. showers rather than steady rain. Decoding the
// parts covers the whole ~40-symbol set without a giant table.
func Condition(id string) string {
	s := strings.TrimPrefix(id, "Dark_")
	sunny := strings.HasSuffix(s, "Sun") && s != "Sun"
	s = strings.TrimSuffix(s, "Sun")
	thunder := strings.Contains(s, "Thunder")
	s = strings.ReplaceAll(s, "Thunder", "")
	if thunder {
		return "Thunder"
	}
	switch s {
	case "":
		return "Clear" // plain "Sun"; also right at night, unlike "Sunny"
	case "LightCloud":
		return "Fair"
	case "PartlyCloud":
		return "Partly cloudy"
	case "Cloud":
		return "Cloudy"
	case "Fog":
		return "Fog"
	case "Drizzle":
		return "Drizzle"
	case "LightRain":
		if sunny {
			return "Light showers"
		}
		return "Light rain"
	case "Rain", "HeavyRain":
		if sunny {
			return "Showers"
		}
		return "Rain"
	case "Sleet", "LightSleet", "HeavySleet":
		return "Sleet"
	case "LightSnow":
		return "Light snow"
	case "Snow", "HeavySnow":
		return "Snow"
	}
	return splitCamel(s)
}

// splitCamel turns an unknown id like "FreezingRain" into "Freezing rain" so a
// symbol added upstream still reads sensibly instead of disappearing.
func splitCamel(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte(' ')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}
