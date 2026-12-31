// Package remotelog reports this device's own log lines to the same
// self-hosted update server tfi-agent syncs from
// (POST /api/tfi/v1/activity_logs/report), so they're visible centrally
// instead of only on the device's serial console.
//
// Lines are queued and sent together once an hour, each with the time it was
// logged. Sending them one by one kept the server's database awake for hours a
// day. Unsent lines are kept on disk, so a restart or power cut doesn't lose them.
//
// It is a diagnostic sink, not part of any critical path: Log always returns
// immediately, saving and sending happen in background goroutines, and any
// failure is logged locally (via the standard log package) and retried at the
// next send. A nil *Client is safe to call methods on
// (they no-op), so callers never need to nil-check before logging.
package remotelog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Level is one of the four levels the API accepts.
type Level string

const (
	LevelDebug Level = "debug"
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

const (
	sendInterval = time.Hour
	// requestTimeout allows for the server and its database both waking up.
	requestTimeout = 30 * time.Second
	sendAttempts   = 3
	retryDelay     = 10 * time.Second
	// maxBatch must not exceed TfiActivityLogger::MAX_BATCH in the API.
	maxBatch = 200
	// maxQueued bounds memory and disk while the server is unreachable. The
	// oldest lines go first.
	maxQueued = 2000
)

// rank orders levels for the minLevel filter. Unrecognised levels rank as
// LevelInfo so a bad config value degrades gracefully rather than silencing
// or flooding the log stream.
func rank(l Level) int {
	switch l {
	case LevelDebug:
		return 0
	case LevelInfo:
		return 1
	case LevelWarn:
		return 2
	case LevelError:
		return 3
	default:
		return 1
	}
}

// ParseLevel maps a config string (e.g. "debug") to a Level, defaulting to
// LevelInfo for empty or unrecognised values.
func ParseLevel(s string) Level {
	switch Level(strings.ToLower(s)) {
	case LevelDebug, LevelInfo, LevelWarn, LevelError:
		return Level(strings.ToLower(s))
	default:
		return LevelInfo
	}
}

// Client posts activity log lines for one device. baseURL/deviceToken/minLevel
// are mutable via Update so a config reload can change them without
// rebuilding the client (and losing its pooled HTTP connections).
type Client struct {
	http       *http.Client
	retryDelay time.Duration
	dirty      chan struct{} // signals that the queue needs saving

	flushMu sync.Mutex // one Flush at a time
	saveMu  sync.Mutex // one Save at a time

	mu          sync.RWMutex // guards everything below
	baseURL     string
	deviceToken string
	minLevel    Level
	path        string // where unsent lines are saved; "" until Start
	queue       []entry
	lastSeq     uint64
}

// New builds a Client. baseURL/deviceToken may be empty — Log is then a no-op
// until a later Update supplies them. Nothing is sent until Start is called.
func New(baseURL, deviceToken string, minLevel Level) *Client {
	c := &Client{
		http:       &http.Client{Timeout: requestTimeout},
		retryDelay: retryDelay,
		dirty:      make(chan struct{}, 1),
	}
	c.Update(baseURL, deviceToken, minLevel)
	return c
}

// Update swaps the target/credentials/filter, e.g. after config.yaml or
// secrets.yaml changes. A nil Client (e.g. a zero-value struct built without
// New, as in tests) is a safe no-op.
func (c *Client) Update(baseURL, deviceToken string, minLevel Level) {
	if c == nil {
		return
	}
	if minLevel == "" {
		minLevel = LevelInfo
	}
	c.mu.Lock()
	c.baseURL, c.deviceToken, c.minLevel = baseURL, deviceToken, minLevel
	c.mu.Unlock()
}

// Log queues one line at the given level. It never blocks on the network or the
// disk and never returns an error: a nil Client, an unconfigured
// baseURL/deviceToken, or a level below the configured minimum are all silent
// no-ops.
func (c *Client) Log(level Level, message string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.baseURL == "" || c.deviceToken == "" || rank(level) < rank(c.minLevel) {
		return
	}
	c.lastSeq++
	c.queue = append(c.queue, entry{
		seq:     c.lastSeq,
		Level:   string(level),
		Message: message,
		// Postgres stores microseconds; sending the same precision lets the
		// server recognise a line it has already saved.
		LoggedAt: time.Now().UTC().Truncate(time.Microsecond),
	})
	c.trimLocked()
	select {
	case c.dirty <- struct{}{}:
	default: // a save is already due
	}
}

// Debug/Info/Warn/Error are convenience wrappers around Log.
func (c *Client) Debug(message string) { c.Log(LevelDebug, message) }
func (c *Client) Info(message string)  { c.Log(LevelInfo, message) }
func (c *Client) Warn(message string)  { c.Log(LevelWarn, message) }
func (c *Client) Error(message string) { c.Log(LevelError, message) }

type entry struct {
	seq      uint64
	Level    string    `json:"level"`
	Message  string    `json:"message"`
	LoggedAt time.Time `json:"logged_at"`
}

type reportBody struct {
	ActivityLogs []entry `json:"activity_logs"`
}

// trimLocked drops the oldest lines past maxQueued. Callers hold c.mu.
func (c *Client) trimLocked() {
	if n := len(c.queue) - maxQueued; n > 0 {
		c.queue = append([]entry(nil), c.queue[n:]...)
	}
}

// Start loads any lines the last run left at path, then keeps the queue saved
// there and sends it on every clock hour until ctx is cancelled.
//
// Sending on the hour, rather than an hour after startup, is deliberate: every
// process and device then reports together, so the server's database wakes once.
func (c *Client) Start(ctx context.Context, path string) {
	if c == nil {
		return
	}
	c.load(path)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.dirty:
				c.Save()
			}
		}
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(UntilNext(time.Now(), sendInterval)):
				c.Flush(ctx)
			}
		}
	}()
}

// UntilNext returns the wait from now to the next multiple of interval on the
// clock (for an hour, the top of the hour). A multiple only seconds away is
// skipped, so a timer that fires slightly early can't run twice.
func UntilNext(now time.Time, interval time.Duration) time.Duration {
	d := now.Truncate(interval).Add(interval).Sub(now)
	if d < 5*time.Second {
		d += interval
	}
	return d
}

// load puts the lines saved at path ahead of any already queued.
func (c *Client) load(path string) {
	var saved []entry
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("remotelog: creating log directory: %v", err)
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil && !os.IsNotExist(err) {
		log.Printf("remotelog: reading saved logs: %v", err)
		saved = nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.path = path
	c.queue = append(saved, c.queue...)
	for i := range c.queue {
		c.lastSeq++
		c.queue[i].seq = c.lastSeq
	}
	c.trimLocked()
}

// Save writes unsent lines to disk so they survive a restart or power cut. It
// runs in the background after each Log; call it directly just before exiting.
func (c *Client) Save() {
	if c == nil {
		return
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()

	c.mu.RLock()
	path := c.path
	data, err := json.Marshal(c.queue)
	c.mu.RUnlock()
	if path == "" {
		return
	}
	// Write then rename, so a power cut can't leave a half-written file.
	if err == nil {
		err = os.WriteFile(path+".new", data, 0o600)
	}
	if err == nil {
		err = os.Rename(path+".new", path)
	}
	if err != nil {
		log.Printf("remotelog: saving logs: %v", err)
	}
}

// Flush sends everything queued, oldest first. Lines leave the queue only once
// the server has accepted them; after repeated failures the rest wait for the
// next hour.
func (c *Client) Flush(ctx context.Context) {
	if c == nil {
		return
	}
	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	failures := 0
	for {
		c.mu.RLock()
		batch := append([]entry(nil), c.queue[:min(len(c.queue), maxBatch)]...)
		baseURL, deviceToken := c.baseURL, c.deviceToken
		c.mu.RUnlock()
		if len(batch) == 0 || baseURL == "" || deviceToken == "" {
			return
		}

		if err := c.send(ctx, baseURL, deviceToken, batch); err != nil {
			failures++
			log.Printf("remotelog: sending %d logs (attempt %d/%d): %v", len(batch), failures, sendAttempts, err)
			if failures >= sendAttempts {
				return
			}
			// The server sleeps when idle, so a first request can fail while it wakes.
			select {
			case <-ctx.Done():
				return
			case <-time.After(c.retryDelay):
			}
			continue
		}
		failures = 0

		last := batch[len(batch)-1].seq
		c.mu.Lock()
		n := 0
		for n < len(c.queue) && c.queue[n].seq <= last {
			n++
		}
		c.queue = append([]entry(nil), c.queue[n:]...)
		c.mu.Unlock()
		c.Save()
	}
}

func (c *Client) send(ctx context.Context, baseURL, deviceToken string, batch []entry) error {
	body, err := json.Marshal(reportBody{ActivityLogs: batch})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/tfi/v1/activity_logs/report", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+deviceToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("server returned %s", resp.Status)
	}
	return nil
}
