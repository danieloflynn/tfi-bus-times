package remotelog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// server records each batch it accepts. It answers with the statuses in turn,
// then 201 once they run out.
type server struct {
	*httptest.Server
	auth     string
	requests int
	batches  [][]entry
}

func startServer(t *testing.T, statuses ...int) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusCreated
		if s.requests < len(statuses) {
			status = statuses[s.requests]
		}
		s.requests++
		s.auth = r.Header.Get("Authorization")
		if status == http.StatusCreated {
			var rb reportBody
			json.NewDecoder(r.Body).Decode(&rb)
			s.batches = append(s.batches, rb.ActivityLogs)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

func newClient(url string, level Level) *Client {
	c := New(url, "tok", level)
	c.retryDelay = time.Millisecond
	return c
}

func messages(es []entry) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.Message)
	}
	return out
}

func assertMessages(t *testing.T, got []entry, want ...string) {
	t.Helper()
	if fmt.Sprint(messages(got)) != fmt.Sprint(want) {
		t.Errorf("messages = %v, want %v", messages(got), want)
	}
}

func TestFlushSendsQueuedLinesInOneRequest(t *testing.T) {
	srv := startServer(t)
	c := newClient(srv.URL, LevelInfo)
	before := time.Now().Add(-time.Second)

	c.Info("first")
	c.Warn("second")
	if srv.requests != 0 {
		t.Fatal("Log must queue, not send")
	}
	c.Flush(context.Background())
	c.Flush(context.Background()) // nothing left to send

	if srv.requests != 1 || srv.auth != "Bearer tok" {
		t.Fatalf("requests = %d, auth = %q; want 1, Bearer tok", srv.requests, srv.auth)
	}
	assertMessages(t, srv.batches[0], "first", "second")
	if e := srv.batches[0][1]; e.Level != "warn" || e.LoggedAt.Before(before) || e.LoggedAt.After(time.Now()) {
		t.Errorf("entry = %+v; want level warn and the time it was logged", e)
	}
}

func TestFlushRetriesWhileServerWakes(t *testing.T) {
	srv := startServer(t, http.StatusBadGateway, http.StatusBadGateway)
	c := newClient(srv.URL, LevelInfo)
	c.Info("hello")

	c.Flush(context.Background())

	if len(srv.batches) != 1 || srv.requests != 3 {
		t.Fatalf("batches = %d, requests = %d; want 1, 3", len(srv.batches), srv.requests)
	}
}

func TestFailedFlushKeepsLinesForNextTime(t *testing.T) {
	srv := startServer(t, 500, 500, 500)
	c := newClient(srv.URL, LevelInfo)
	c.Info("early")
	c.Flush(context.Background())
	c.Info("late")

	c.Flush(context.Background())

	if len(srv.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(srv.batches))
	}
	assertMessages(t, srv.batches[0], "early", "late")
}

func TestLargeQueueIsSentInBatches(t *testing.T) {
	srv := startServer(t)
	c := newClient(srv.URL, LevelInfo)
	for i := 0; i < maxBatch+1; i++ {
		c.Info(fmt.Sprint(i))
	}

	c.Flush(context.Background())

	if len(srv.batches) != 2 || len(srv.batches[0]) != maxBatch {
		t.Fatalf("got %d batches", len(srv.batches))
	}
	assertMessages(t, srv.batches[1], fmt.Sprint(maxBatch))
}

func TestQueueDropsOldestWhenFull(t *testing.T) {
	c := newClient("http://unused.invalid", LevelInfo)
	for i := 0; i < maxQueued+1; i++ {
		c.Info(fmt.Sprint(i))
	}
	if len(c.queue) != maxQueued || c.queue[0].Message != "1" {
		t.Errorf("len = %d, oldest = %q; want %d, 1", len(c.queue), c.queue[0].Message, maxQueued)
	}
}

func TestUnsentLinesSurviveRestart(t *testing.T) {
	srv := startServer(t)
	path := filepath.Join(t.TempDir(), "new-dir", "unsent.json")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old := newClient(srv.URL, LevelInfo)
	old.Start(ctx, path)
	old.Info("shutting down")
	logged := old.queue[0].LoggedAt
	old.Save()

	c := newClient(srv.URL, LevelInfo)
	c.Info("starting up") // logged before Start, so must follow the saved line
	c.Start(ctx, path)
	c.Flush(ctx)

	assertMessages(t, srv.batches[0], "shutting down", "starting up")
	if !srv.batches[0][0].LoggedAt.Equal(logged) {
		t.Errorf("logged_at = %v, want the original %v", srv.batches[0][0].LoggedAt, logged)
	}
	if data, _ := os.ReadFile(path); string(data) != "[]" && string(data) != "null" {
		t.Errorf("saved file = %s; want it empty after sending", data)
	}
}

func TestCorruptSavedFileIsIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsent.json")
	os.WriteFile(path, []byte(`[{"level":`), 0o600)
	c := newClient("http://unused.invalid", LevelInfo)
	c.load(path)
	c.Info("still works")
	assertMessages(t, c.queue, "still works")
}

func TestLevelFiltering(t *testing.T) {
	c := newClient("http://unused.invalid", LevelWarn)
	c.Debug("debug")
	c.Info("info")
	c.Warn("warn")
	assertMessages(t, c.queue, "warn")
}

func TestNoOpWithoutCredentials(t *testing.T) {
	for _, c := range []*Client{New("http://x.invalid", "", LevelInfo), New("", "tok", LevelInfo)} {
		c.Info("should not queue")
		if len(c.queue) != 0 {
			t.Errorf("queued %v without credentials", messages(c.queue))
		}
	}
}

func TestNilClientIsSafe(t *testing.T) {
	var c *Client
	c.Update("", "", LevelInfo)
	c.Start(context.Background(), "unused")
	c.Error("nil client should not panic")
	c.Save()
	c.Flush(context.Background())
}

func TestUpdateChangesTarget(t *testing.T) {
	srv := startServer(t)
	c := newClient("http://old.invalid", LevelInfo)
	c.Info("hello")
	c.Update(srv.URL, "tok2", LevelInfo)
	c.Flush(context.Background())
	if len(srv.batches) != 1 || srv.auth != "Bearer tok2" {
		t.Errorf("batches = %d, auth = %q", len(srv.batches), srv.auth)
	}
}

func TestUntilNext(t *testing.T) {
	at := func(m, s int) time.Time { return time.Date(2026, 12, 31, 9, m, s, 0, time.UTC) }
	cases := []struct {
		now      time.Time
		interval time.Duration
		want     time.Duration
	}{
		{at(20, 0), time.Hour, 40 * time.Minute},
		{at(20, 0), 15 * time.Minute, 10 * time.Minute},
		{at(0, 0), time.Hour, time.Hour},
		{at(59, 58), time.Hour, time.Hour + 2*time.Second}, // fired early: skip to the next one
	}
	for _, tc := range cases {
		if got := UntilNext(tc.now, tc.interval); got != tc.want {
			t.Errorf("UntilNext(%v, %v) = %v, want %v", tc.now, tc.interval, got, tc.want)
		}
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]Level{
		"debug":   LevelDebug,
		"info":    LevelInfo,
		"warn":    LevelWarn,
		"error":   LevelError,
		"DEBUG":   LevelDebug,
		"":        LevelInfo,
		"bogus":   LevelInfo,
		"warning": LevelInfo,
	}
	for in, want := range cases {
		if got := ParseLevel(in); got != want {
			t.Errorf("ParseLevel(%q) = %q, want %q", in, got, want)
		}
	}
}
