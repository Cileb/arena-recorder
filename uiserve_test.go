package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestServeUI runs the settings page with sample data for a screenshot.
// Run with UI_URL_FILE=path; it serves for UI_SECONDS seconds.
func TestServeUI(t *testing.T) {
	out := os.Getenv("UI_URL_FILE")
	if out == "" {
		t.Skip("set UI_URL_FILE")
	}
	tmp := t.TempDir()
	logs := filepath.Join(tmp, "World of Warcraft", "_retail_", "Logs")
	_ = os.MkdirAll(logs, 0o755)
	cfg := DefaultConfig()
	cfg.OBS.Password = "hunter2hunter2"
	cfg.WowLogsFolder = `D:\Games\Blizzard\World of Warcraft\World of Warcraft\_retail_\Logs`
	if os.Getenv("UI_BAD") != "" {
		cfg.WowLogsFolder = logs
	}
	cfg.CompNames = map[string]string{"RM Pres": "Rogue + Mage + Evoker healer"}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = newFakePlatform()
	e.Start()
	ui, err := NewSettingsUI(e)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	ui.GetStartup = func() bool { return on }
	ui.SetStartup = func(v bool) error { on = v; return nil }
	_ = os.WriteFile(out, []byte(ui.URL()), 0o644)
	secs := 150
	time.Sleep(time.Duration(secs) * time.Second)
}
