package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// StopConfig identifies one physical bus stop.
type StopConfig struct {
	StopNumber string `yaml:"stop_number"`
	Label      string `yaml:"label"`
	// WalkingMinutes is how long it takes to walk to this stop. Arrivals
	// sooner than this are hidden — you couldn't get there in time anyway.
	// 0 (or omitted) disables the filter for this stop.
	WalkingMinutes int `yaml:"walking_minutes"`
}

// WeatherConfig locates the header weather forecast. Leaving both coordinates
// unset (0) disables the weather label entirely.
type WeatherConfig struct {
	Latitude  float64 `yaml:"latitude"`
	Longitude float64 `yaml:"longitude"`
}

// Enabled reports whether a location is configured. (0, 0) is in the Gulf of
// Guinea, so treating it as "unset" costs nothing for an Irish board.
func (w WeatherConfig) Enabled() bool { return w.Latitude != 0 || w.Longitude != 0 }

// Config is loaded from config.yaml at startup.
type Config struct {
	APIKey            string       `yaml:"api_key"`
	StaticURL         string       `yaml:"static_url"`
	LiveURL           string       `yaml:"live_url"`
	Stops             []StopConfig `yaml:"stops"`
	Routes            []string     `yaml:"routes"` // empty = show all routes
	PollIntervalSec   int          `yaml:"poll_interval_seconds"`
	// StaticRefreshSec is how often (seconds) the running process re-checks the
	// upstream GTFS static feed and rebuilds its in-memory dataset. TFI
	// republishes the feed ~weekly and the trip IDs change when it does, so
	// without this the dataset goes stale and realtime updates stop matching.
	// 0 = daily default (86400); a negative value disables periodic refresh.
	StaticRefreshSec  int          `yaml:"static_refresh_seconds"`
	// FeedWatchdogSec is how long the process may go without a *successful*
	// realtime poll before it exits non-zero so systemd restarts it. It is a
	// last-resort liveness net for the class of failure where the process is
	// alive but no longer functioning (a wedged goroutine, a driver that stops
	// accepting frames) — the board keeps drawing, but every arrival has
	// silently reverted to its scheduled time. A restart costs a few seconds
	// (the static dataset reloads from the gob cache), so tripping it during a
	// genuine upstream outage is harmless. 0 = default (1800); negative disables.
	FeedWatchdogSec   int          `yaml:"feed_watchdog_seconds"`
	MaxMinutes        int          `yaml:"max_minutes"`
	MaxPages          int          `yaml:"max_pages"`             // max pages to cycle (0 = unlimited)
	PageIntervalSec   int          `yaml:"page_interval_seconds"` // seconds between pages (default: 5)
	DisplayModel      string       `yaml:"display_model"`      // "lcd"
	FramebufferDevice string       `yaml:"framebuffer_device"` // default "/dev/fb0"
	DataDir           string       `yaml:"data_dir"`
	StartTime         string       `yaml:"start_time"` // e.g. "07:00" — display powers on
	StopTime          string       `yaml:"stop_time"`  // e.g. "22:00" — display powers off
	// Weather shows a current-conditions label in the HD header (Met Éireann
	// forecast for this point). Optional; omitted = no weather.
	Weather WeatherConfig `yaml:"weather"`

	// BaseURL/DeviceToken authenticate tfi-display to the same update server
	// tfi-agent already syncs config/releases with (see agent.secretSettings).
	// They live in secrets.yaml, not here — see LoadWithSecrets — but the yaml
	// tags let loadFile/Load populate them directly for single-file test setups.
	// Used only for optional remote activity-log reporting (remotelog package);
	// empty values simply mean remote logging is disabled.
	BaseURL        string `yaml:"base_url"`
	DeviceToken    string `yaml:"device_token"`
	RemoteLogLevel string `yaml:"remote_log_level"` // debug/info/warn/error, default info
}

type secretsFile struct {
	APIKey      string `yaml:"api_key"`
	BaseURL     string `yaml:"base_url"`
	DeviceToken string `yaml:"device_token"`
}

// loadFile reads and parses a YAML config file, applies defaults, and validates
// structure (schedule times, stops). It does NOT validate api_key.
func loadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %q: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	// Defaults
	if cfg.StaticURL == "" {
		cfg.StaticURL = "https://www.transportforireland.ie/transitData/Data/GTFS_Realtime.zip"
	}
	if cfg.LiveURL == "" {
		cfg.LiveURL = "https://api.nationaltransport.ie/gtfsr/v2/TripUpdates"
	}
	if cfg.PollIntervalSec == 0 {
		cfg.PollIntervalSec = 60
	}
	// 0 means "unset" → daily refresh. A negative value is an explicit opt-out
	// (the refresher treats <= 0 as disabled), so leave negatives untouched.
	if cfg.StaticRefreshSec == 0 {
		cfg.StaticRefreshSec = 86400
	}
	// 0 means "unset" → 30 minutes. A negative value is an explicit opt-out
	// (main.go treats <= 0 as disabled), so leave negatives untouched.
	if cfg.FeedWatchdogSec == 0 {
		cfg.FeedWatchdogSec = 1800
	}
	if cfg.MaxMinutes == 0 {
		cfg.MaxMinutes = 90
	}
	if cfg.PageIntervalSec == 0 {
		cfg.PageIntervalSec = 5
	}
	if cfg.DisplayModel == "" {
		cfg.DisplayModel = "lcd"
	}
	if cfg.FramebufferDevice == "" {
		cfg.FramebufferDevice = "/dev/fb0"
	}
	if cfg.DataDir == "" {
		if cacheDir, err := os.UserCacheDir(); err == nil {
			cfg.DataDir = filepath.Join(cacheDir, "tfi-display")
		} else {
			cfg.DataDir = filepath.Join(os.TempDir(), "tfi-display")
		}
	}

	// Schedule validation: both must be set, or neither.
	if (cfg.StartTime == "") != (cfg.StopTime == "") {
		return nil, fmt.Errorf("start_time and stop_time must both be set or both be unset")
	}
	if cfg.StartTime != "" {
		if _, err := time.Parse("15:04", cfg.StartTime); err != nil {
			return nil, fmt.Errorf("invalid start_time %q: expected HH:MM 24-hour format", cfg.StartTime)
		}
		if _, err := time.Parse("15:04", cfg.StopTime); err != nil {
			return nil, fmt.Errorf("invalid stop_time %q: expected HH:MM 24-hour format", cfg.StopTime)
		}
	}

	if w := cfg.Weather; w.Enabled() && (w.Latitude < -90 || w.Latitude > 90 || w.Longitude < -180 || w.Longitude > 180) {
		return nil, fmt.Errorf("weather: latitude/longitude out of range (%v, %v)", w.Latitude, w.Longitude)
	}

	if len(cfg.Stops) == 0 {
		return nil, fmt.Errorf("at least one stop must be configured")
	}
	for i, s := range cfg.Stops {
		if s.StopNumber == "" {
			return nil, fmt.Errorf("stop[%d]: stop_number is required", i)
		}
		// A negative walking time is meaningless; treat it as "no filter".
		if s.WalkingMinutes < 0 {
			cfg.Stops[i].WalkingMinutes = 0
		}
	}

	return &cfg, nil
}

// Load reads and validates a single YAML config file (may include api_key), applying defaults.
// Preserved for tests and one-file setups.
func Load(path string) (*Config, error) {
	cfg, err := loadFile(path)
	if err != nil {
		return nil, err
	}
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("api_key is required")
	}
	return cfg, nil
}

// LoadWithSecrets loads config.yaml then sources api_key from (in priority order):
//  1. secretsPath file, if non-empty and the file exists
//  2. TFI_API_KEY environment variable
//  3. api_key field already present in config.yaml (transitional compat)
//
// Returns an error if api_key is still empty after all sources.
// A missing secrets file is non-fatal; a malformed one is an error.
func LoadWithSecrets(configPath, secretsPath string) (*Config, error) {
	cfg, err := loadFile(configPath)
	if err != nil {
		return nil, err
	}

	// 1. Secrets file (highest priority — overrides any key baked into config.yaml)
	if secretsPath != "" {
		data, err := os.ReadFile(secretsPath)
		if err == nil {
			var s secretsFile
			if err := yaml.Unmarshal(data, &s); err != nil {
				return nil, fmt.Errorf("parsing secrets file %q: %w", secretsPath, err)
			}
			if s.APIKey != "" {
				cfg.APIKey = s.APIKey
			}
			// Same secrets file tfi-agent reads base_url/device_token from — reuse
			// it here so tfi-display can also authenticate remote log reports to
			// the update server, without a second credential to manage.
			if s.BaseURL != "" {
				cfg.BaseURL = s.BaseURL
			}
			if s.DeviceToken != "" {
				cfg.DeviceToken = s.DeviceToken
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading secrets file %q: %w", secretsPath, err)
		} else {
			log.Printf("secrets file %q not found, falling back to TFI_API_KEY env var or config file", secretsPath)
		}
	}

	// 2. Environment variable (overrides config.yaml but not secrets file)
	if cfg.APIKey == "" {
		if key := os.Getenv("TFI_API_KEY"); key != "" {
			cfg.APIKey = key
		}
	}

	// 3. api_key in config.yaml is already in cfg.APIKey from loadFile (transitional compat)

	if cfg.APIKey == "" {
		return nil, fmt.Errorf("api_key is required: set in %s or TFI_API_KEY env var", secretsPath)
	}
	return cfg, nil
}
