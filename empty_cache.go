package main

import (
	"log/slog"
	"time"

	"tfi-display/config"
	"tfi-display/display"
	"tfi-display/gtfs"
	"tfi-display/remotelog"
)

// emptyCache memoises one stop's empty-section explanation. ExplainEmpty scans
// every stop time across ~9 service days — far heavier than the per-render
// QueryArrivals hour scan — so it must not run on every 5 s page tick. Its
// answer can only change when the minute rolls over (the clock moves past a
// departure), a new realtime poll lands (cancellations), or the static dataset
// is swapped, so those three form the cache key.
type emptyCache struct {
	minute time.Time
	poll   time.Time
	db     *gtfs.StaticDB

	title, detail string
}

// explain returns the cached (title, detail) for stop s, recomputing when the
// key changes. A change of title is logged (locally and remotely) because it
// marks a real transition worth seeing in the device logs — e.g. the board
// noticing that a planned closure has started.
func (c *emptyCache) explain(db *gtfs.StaticDB, live *gtfs.LiveStore, s config.StopConfig,
	cfg *config.Config, routeFilter map[string]bool, now time.Time, rlog *remotelog.Client) (string, string) {

	minute := now.Truncate(time.Minute)
	poll := live.PollTime()
	if c.db == db && c.minute.Equal(minute) && c.poll.Equal(poll) && c.title != "" {
		return c.title, c.detail
	}
	r := gtfs.ExplainEmpty(db, live, s.StopNumber, now, cfg.MaxMinutes, s.WalkingMinutes, routeFilter)
	title, detail := display.EmptyText(r, now)
	if title != c.title {
		slog.Info("empty section explained", "stop", s.StopNumber, "reason", title, "detail", detail)
		rlog.Info("stop " + s.StopNumber + " empty: " + title + " (" + detail + ")")
	}
	c.minute, c.poll, c.db = minute, poll, db
	c.title, c.detail = title, detail
	return title, detail
}

// reset forgets the cached explanation once the stop has arrivals again, so
// the next empty spell is recomputed (and logged) afresh.
func (c *emptyCache) reset() { *c = emptyCache{} }
