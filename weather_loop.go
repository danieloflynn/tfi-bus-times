package main

import (
	"context"
	"log/slog"
	"time"

	"tfi-display/config"
	"tfi-display/remotelog"
	"tfi-display/weather"
)

const (
	// weatherInterval is the normal refresh cadence. Met Éireann's model runs
	// a few times a day and the label shows hour-level conditions, so 15 min
	// is plenty and keeps the ~100 KB fetch negligible.
	weatherInterval = 15 * time.Minute
	// weatherRetry is the cadence after a failure, so a blip at boot (before
	// WiFi is up) doesn't leave the header blank for a quarter of an hour.
	weatherRetry = 2 * time.Minute
)

// runWeather fetches the forecast now and then periodically, publishing the
// label into store. It never returns. Failures are logged and retried; the
// header simply hides the label once it's older than weather.MaxAge.
func runWeather(wc config.WeatherConfig, store *weather.Store, rlog *remotelog.Client) {
	client := &weather.Client{Latitude: wc.Latitude, Longitude: wc.Longitude}
	failing := false
	for {
		sum, err := client.Fetch(context.Background(), time.Now())
		wait := weatherInterval
		if err != nil {
			wait = weatherRetry
			slog.Warn("weather fetch failed", "err", err)
			// Report remotely only on the transition into failure: an offline
			// board would otherwise send a warning every retry.
			if !failing {
				rlog.Warn("weather fetch failed: " + err.Error())
			}
			failing = true
		} else {
			store.Set(sum)
			slog.Debug("weather updated", "label", sum.Label())
			if failing {
				rlog.Info("weather fetch recovered")
			}
			failing = false
		}
		time.Sleep(wait)
	}
}
