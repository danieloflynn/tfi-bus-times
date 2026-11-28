package config

import "testing"

func TestWeatherConfig(t *testing.T) {
	p := writeTemp(t, "config.yaml", configEdgeMinimalStops)
	cfg, err := loadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Weather.Enabled() {
		t.Error("weather must be disabled when no location is configured")
	}

	p = writeTemp(t, "config.yaml", "weather:\n  latitude: 53.32\n  longitude: -6.21\n"+configEdgeMinimalStops)
	cfg, err = loadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Weather.Enabled() || cfg.Weather.Latitude != 53.32 || cfg.Weather.Longitude != -6.21 {
		t.Errorf("weather = %+v", cfg.Weather)
	}

	p = writeTemp(t, "config.yaml", "weather:\n  latitude: 153.3\n  longitude: -6.2\n"+configEdgeMinimalStops)
	if _, err := loadFile(p); err == nil {
		t.Error("expected error for out-of-range latitude")
	}
}
