package display_test

import (
	"image"
	"testing"
	"time"

	"tfi-display/display"
	"tfi-display/fonts"
	"tfi-display/gtfs"

	"golang.org/x/image/font"
)

func TestEmptyText(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC) // Saturday
	cases := []struct {
		r             gtfs.EmptyReason
		title, detail string
	}{
		{gtfs.EmptyReason{Kind: gtfs.EmptyNoServiceToday, Next: time.Date(2026, 11, 30, 5, 48, 0, 0, time.UTC)},
			"No services scheduled today", "Next: Mon 05:48"},
		{gtfs.EmptyReason{Kind: gtfs.EmptyNoServiceToday}, "No services scheduled today", "None scheduled in the next week"},
		{gtfs.EmptyReason{Kind: gtfs.EmptyFinished, Next: time.Date(2026, 11, 29, 7, 5, 0, 0, time.UTC)},
			"No more services today", "Next: Tomorrow 07:05"},
		{gtfs.EmptyReason{Kind: gtfs.EmptyAllCancelled, Next: time.Date(2026, 11, 28, 14, 32, 0, 0, time.UTC)},
			"Services cancelled", "Next: 14:32"},
		{gtfs.EmptyReason{Kind: gtfs.EmptyGap}, "No departures", ""},
	}
	for _, c := range cases {
		title, detail := display.EmptyText(c.r, now)
		if title != c.title || detail != c.detail {
			t.Errorf("EmptyText(%+v) = %q / %q, want %q / %q", c.r, title, detail, c.title, c.detail)
		}
	}
}

// litIn counts non-black pixels in r.
func litIn(img *image.Gray, r image.Rectangle) int {
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.GrayAt(x, y).Y != 0 {
				n++
			}
		}
	}
	return n
}

func TestHDEmptyDetailLineDrawn(t *testing.T) {
	now := time.Now()
	plain := display.Render([]display.StopSection{{Label: "Dart"}}, now, now, 1024, 600)
	withDetail := display.Render([]display.StopSection{{Label: "Dart",
		EmptyTitle: "No services scheduled today", EmptyDetail: "Next: Mon 05:48"}}, now, now, 1024, 600)
	body := image.Rect(0, 70, 1024, 600)
	if litIn(withDetail, body) <= litIn(plain, body) {
		t.Error("expected the reason + detail to draw more than the plain message")
	}
}

func TestHDWeatherDrawnAfterVersion(t *testing.T) {
	orig := display.Version
	display.Version = "v43"
	t.Cleanup(func() { display.Version = orig })

	now := time.Now()
	// The weather label starts right of the version; check the band between
	// the version's end and the middle of the header.
	start := 4 + headerWidth("v43")
	band := image.Rect(start, 0, 512, 30)

	r := &display.Renderer{}
	if n := litIn(r.Render(nil, now, now, 1024, 600), band); n != 0 {
		t.Fatalf("header band should be blank without weather, got %d lit pixels", n)
	}
	r.Weather = "9°C Drizzle · Rain 40%"
	if litIn(r.Render(nil, now, now, 1024, 600), band) == 0 {
		t.Fatal("expected weather label in the header after the version")
	}
}

// headerWidth measures s in the header face, as the renderer does.
func headerWidth(s string) int {
	return font.MeasureString(fonts.HeaderFace, s).Ceil()
}
