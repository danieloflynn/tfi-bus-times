# TFI Display

Real-time bus/tram/DART departure board for a Raspberry Pi Zero 2W. Fetches GTFS static +
GTFS-RT data from the Transport for Ireland API and renders it to a 7" 1024×600 LCD by
writing pixels straight to `/dev/fb0` — no desktop environment. A companion `tfi-agent`
keeps the binary and config up to date from a self-hosted update server.

Keep this file current: when you add a package, config field, or pattern a future session
must respect, update it in the same change. Long-form rationale belongs in code comments;
this file holds the map and the rules.

## Commands

```sh
make test               # go test ./...  (CI runs go test -race ./... — use that for concurrency changes)
make preview            # render a preview PNG from fixture data (no API key) — use for display changes
make run-mock           # run locally with the mock driver (PNGs → mock_output/)
make build              # host build → build/
make build-pi           # ARM64 cross-compile of tfi-display (must succeed before finishing)
make build-agent-pi     # ARM64 cross-compile of tfi-agent
make deploy / deploy-agent   # scp + systemd install to the Pi (set PI_HOST in Makefile)
```

Debug tools: `go run ./tools/inspectfeed <feed.gtfsr>` dumps a captured RT feed;
`tools/maketestdata` regenerates fixtures from a capture.

## Stack

Go 1.27 · `golang.org/x/image` (font rendering) ·
`google.golang.org/protobuf` + `protowire` (GTFS-RT) · `gopkg.in/yaml.v3` (config).
Exact versions: `go.mod`.

## Architecture

- **`main.go`** — orchestration. Loads config, builds the `StaticDB`, starts the RT poller,
  and runs three tickers: refresh (re-render), page (advance arrival page), schedule
  (wake/sleep). Also runs the background static refresher, feed watchdog, and weather
  (`weather_loop.go`) goroutines. `renderAndDisplay` queries each stop and windows the results
  into pages; for an empty stop it fills the section's reason via `empty_cache.go`.
- **`config/`** — YAML loading, defaults, validation. `LoadWithSecrets(config, secrets)` is the
  production entry point (`api_key`: secrets.yaml → `TFI_API_KEY` → config.yaml);
  `Load(path)` is for tests.
- **`gtfs/`**
  - `static.go` — downloads the GTFS ZIP, parses it (filtered to configured stops) into
    `StaticDB`, caches it as gob. `LoadOrBuild` at startup, `MaybeRebuild` while running.
  - `db.go` — `gtfs.DB`, an `atomic.Pointer[StaticDB]` for live swaps.
  - `realtime.go` / `realtime_decode.go` — `Poller` fetches TripUpdates; a custom streaming
    wire-format decoder fills the concurrent-safe `LiveStore` (delays, cancellations, added trips).
  - `arrivals.go` — `QueryArrivals[Into]` joins static + live into a time-sorted `[]Arrival` for a stop.
  - `tripmatch.go` — fallback that matches an RT trip whose `trip_id` isn't in `StaticDB` by
    route + direction + start time + service day (`StaticDB.TripsByStart`).
  - `explain.go` — `ExplainEmpty` classifies an empty stop (no service today / all cancelled /
    finished / gap) and finds the next scheduled departure, from the timetable + RT cancellations.
  - `httpclient.go` — the package's only HTTP clients.
- **`display/`** — `renderer_hd.go` (≥ 800 px, primary: per-stop section bands, Atkinson
  Hyperlegible from `fonts/`, columns scaled from a 1872-px base); `renderer.go` (legacy
  small/e-ink path, plus the reusable `Renderer`, which carries the header `Weather` label);
  `empty.go` (`EmptyText`: reason → section text); `version.go`; `driver/` (`Driver` interface,
  `lcd_dpi.go` for RGB565 framebuffer output, `mock.go` for PNG output).
- **`fonts/`** — embedded TTF and pre-built faces (`HeaderFace`, `BodyFace`, `RouteFace`, `SmallFace`, `TinyFace`).
- **`agent/`, `cmd/agent/`** — `tfi-agent`: each cycle checks `/api/tfi/v1/latest` for a new
  binary and `/api/tfi/v1/config_files/fetch` for config, installing via `updater`.
- **`updater/`** — install logic with no network calls: `Run` (binary) and `ApplyConfig`
  (config file), each doing backup → atomic write → service restart → verify → rollback.
- **`remotelog/`** — queues device logs on disk and sends them to the update server hourly, on the hour.
- **`weather/`** — Met Éireann point-forecast client (no key, CC BY 4.0) → header label
  (`Summary.Label`), published through an atomic `Store` that hides labels older than 3 h.
- **`hardware_linux.go` / `hardware_stub.go`** — build-tag split, so the binary also builds on macOS for mock runs.

## Invariants — don't break these

Each of these fixed a real failure on the device. The full story is in the comments at the
referenced code.

**Data correctness**
- Never hold a `*StaticDB` across cycles — call `dbHolder.Load()` each time you need it (`parse`
  snapshots once at the top). TFI republishes static data ~weekly with new trip IDs; a stale
  DB makes every RT lookup miss, and arrivals silently revert to scheduled times.
- The background refresher (`static_refresh_seconds`) prefers off-hours when a schedule is set,
  but runs anyway after 2× the interval. On failure, `staticRetryAt` retries within an hour, not a day.
- `StopTimes` is bucketed `stop → scheduled hour → []StopTime`. `QueryArrivals` scans
  `lookbackHours` (3) behind `now` so severely delayed trips aren't dropped. Delays beyond that are lost.
- 12-hour rule: GTFS times may exceed 24:00; a schedule more than 12 h behind `now` belongs to tomorrow.
- Added trips (`ADDED`): resolve raw `stop_id`s via `StopIDToNumber`, show unresolved routes even
  under a whitelist (`RouteResolved`), and fall back to `departure` when `arrival` is absent.
- Walking cutoff is strictly-under: an arrival exactly at `now + walking_minutes` is shown.
- TFI's live feed can move an operator to new trip IDs days before the static ZIP does (Dec 2026:
  Dublin Bus and Irish Rail), so every one of its arrivals reverts to scheduled. `resolveTrip` then
  matches by route + direction + start time on `start_date`; it refuses ambiguous matches and needs
  `direction_id`. `TripsByStart` relies on `stop_times.txt` being grouped by trip (TFI's is sorted) and is
  dropped if it isn't. Delays and cancellations are stored under the *static* trip ID.
- A blank `trip_headsign` falls back to the trip's last stop name (TFI's 2 Dec 2026 ZIP left a third
  of Irish Rail blank). It comes from the same per-trip runs as `TripsByStart`. Bump `schemaVer` when a
  change alters what the build produces, so the Pi's gob cache is rebuilt rather than reused.
- Diagnostic logs on the per-render path go through `LiveStore.DiagLogOnce`, at most once per poll.
- `ExplainEmpty` scans ~9 service days of stop times. Call it only for empty sections and only via
  `emptyCache`, which recomputes when the minute, the poll, or the StaticDB changes. Planned closures
  show up as missing trips in the static feed — that's what "No services scheduled today" detects.
  RT cancellations are keyed by trip ID, which recurs daily, so they're only trusted within 12 h.

**Reliability**
- In `gtfs/`, never use `http.DefaultClient`/`http.Get`/`http.Head` — only the bounded clients in
  `httpclient.go` (`TestNoDefaultHTTPClient` enforces this). The Pi's WiFi drops sockets silently,
  and an unbounded request wedges the poller forever. Any new network code elsewhere needs the same
  bounded-timeout treatment (`weather/` has its own bounded client).
- Feed watchdog (`feed_watchdog_seconds`) exits the process when polls stop succeeding.
  `tfi-display.service` relies on `Restart=always` and orders after `time-sync.target` (the Pi has no RTC).
- The header shows `! STALE` past `display.StaleAfter` (`staleThreshold`: 10 missed polls, floored at 10 min). Don't make it twitchier.
- `remotelog` must never block or crash the device: saves and POSTs run in the background, failures are
  retried the next hour, nil-receiver-safe. Call `Save()` before any `os.Exit`, or the last lines are lost.
- The agent stages downloads in `/var/lib/tfi-agent/staging`, never the exe dir (writing over the
  running binary fails with `ETXTBSY`). Installs use `.new` + rename and keep a `.prev` copy.
- The agent installs when the version *differs* (so central rollbacks propagate). It blacklists
  versions that fail to *install*, but reports failed *downloads* as non-blacklisting `update_error`s.
- `base_url`/`device_token`/`api_key` live in `secrets.yaml`, which the agent never writes. The
  agent reads its settings leniently (not via `config.LoadWithSecrets`) so a broken display config can't stop it.

**Performance (Pi Zero 2W — renders every ~5 s, polls every 60 s)**
- Reuse the frame buffer via `display.Renderer`; render paths reset the background in place.
  Never hold the returned image past the next `Render`.
- Keep `QueryArrivals`/`IsServiceActive` allocation-free: stack arrays, struct dedup keys,
  `appendYYYYMMDD` + `db.Exceptions[string(buf)]`. No `time.Format`, `fmt.Sprintf`, or string
  concatenation there; prefer `slices.SortFunc`.
- RT parsing uses the streaming `protowire` decoder, not `proto.Unmarshal`. To use a new field, add
  its number constant and a case in the relevant `decode*` function. It must return errors, never
  panic — covered by the fuzz target and `pipeline_golden_test.go`.

**Hardware & build**
- The LCD driver (`display/driver/lcd_dpi.go`) writes directly to the Linux framebuffer. Keep hardware
  code there and in `hardware_linux.go`, both build-tagged `linux`.
- The board version (`display.Version`, shown top-left on the HD header) is injected with
  `-ldflags "-X tfi-display/display.Version=v<commit count>"`. The release workflow needs `fetch-depth: 0`.

## Configuration

On the Pi: `/etc/tfi-display/secrets.yaml` (root, mode 600: `api_key`, `base_url`,
`device_token`) and `/etc/tfi-display/config.yaml` (everything else; may be overwritten by the
agent). Start from `secrets.yaml.example` and `config.yaml.example`. Both binaries take
`-config` and `-secrets` flags (see the `.service` files).

| Field                       | Default       | Notes |
| --------------------------- | ------------- | ----- |
| `stops`                     | —             | Required. `stop_number` + `label` (+ optional `walking_minutes`) |
| `stops[].walking_minutes`   | 0 (off)       | Hide arrivals sooner than this many minutes |
| `routes`                    | (all)         | Optional whitelist of route short names |
| `poll_interval_seconds`     | 60            | Realtime fetch cadence |
| `static_refresh_seconds`    | 86400         | Static rebuild cadence while running; negative disables |
| `feed_watchdog_seconds`     | 1800          | Exit after this long without a successful poll; negative disables |
| `page_interval_seconds`     | 5             | Page advance cadence |
| `max_pages`                 | 0 (unlimited) | Cap on page cycling per section |
| `max_minutes`               | 90            | Lookahead window |
| `display_model`             | `lcd`         | Display type |
| `framebuffer_device`        | `/dev/fb0`    | |
| `start_time` / `stop_time`  | (unset)       | HH:MM wake/sleep; set both or neither; overnight ranges OK |
| `update_interval_seconds`   | 3600          | Agent check cadence |
| `remote_log_level`          | `info`        | debug/info/warn/error sent via `remotelog` |
| `weather.latitude/longitude`| (unset → off) | Header weather location (Met Éireann forecast) |

## Workflow

- No spec or plan document is needed. Start working once the task is clear.
- Never commit to `main`. Work on a feature branch; every change lands via a PR to `main`.
- Write tests alongside changes. `make test` must pass before you move on (use `-race` when
  touching goroutines or shared state). Run `make preview` and inspect the PNG for display changes,
  and `make build-pi` before finishing.
- Comment non-obvious code with *why*, not just *what*, and update this file for new patterns or config fields.
- When everything is green, commit the files by name (never `git add .`/`-A`), push, and open a PR
  to `main` with a concise summary — no need to wait for confirmation.
