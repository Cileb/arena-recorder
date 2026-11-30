package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type OBSConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Password string `json:"password"`
}

type Config struct {
	WowLogsFolder string    `json:"wowLogsFolder"`
	OBS           OBSConfig `json:"obs"`
	// SetupOBSWebSocket turns on OBS's WebSocket server and reads its password
	// from OBS's own settings, so the obs host/port/password above aren't needed.
	SetupOBSWebSocket bool          `json:"setupOBSWebSocket"`
	ManageOBS         bool          `json:"manageOBS"`
	OBSPath           string        `json:"obsPath"`
	StartOBSWithWoW   bool          `json:"startOBSWithWoW"`
	CloseOBSWithWoW   bool          `json:"closeOBSWithWoW"`
	RecordRated       bool          `json:"recordRated"`
	RecordUnrated     bool          `json:"recordUnrated"`
	Brackets          []string      `json:"brackets"`
	StopDelaySeconds  int           `json:"stopDelaySeconds"`
	MaxMatchMinutes   int           `json:"maxMatchMinutes"`
	RenameRecordings  bool          `json:"renameRecordings"`
	ShowNotifications bool          `json:"showNotifications"`
	PollIntervalMs    int           `json:"pollIntervalMs"`
	Cleanup           CleanupConfig `json:"cleanup"`
	LowDiskWarningGB  float64       `json:"lowDiskWarningGB"`
	CheckForUpdates   bool          `json:"checkForUpdates"`
	Sharing           SharingConfig `json:"sharing"`
	// CompNames adds or overrides comp names, e.g. "RMD": "Rogue + Mage + Druid healer".
	CompNames map[string]string `json:"compNames"`
}

func DefaultConfig() Config {
	return Config{
		WowLogsFolder:     "auto",
		OBS:               OBSConfig{Host: "127.0.0.1", Port: 4455, Password: ""},
		SetupOBSWebSocket: true,
		ManageOBS:         true,
		OBSPath:           "auto",
		StartOBSWithWoW:   true,
		CloseOBSWithWoW:   true,
		RecordRated:       true,
		RecordUnrated:     true,
		Brackets:          []string{},
		StopDelaySeconds:  5,
		MaxMatchMinutes:   45,
		RenameRecordings:  true,
		ShowNotifications: true,
		PollIntervalMs:    500,
		CompNames:         map[string]string{},
		Cleanup:           CleanupConfig{MaxAgeDays: 30},
		LowDiskWarningGB:  10,
		CheckForUpdates:   true,
		Sharing:           defaultSharing(),
	}
}

// AppDir is where config.json and the log live: %APPDATA%\ArenaRecorder on Windows.
func AppDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		exe, _ := os.Executable()
		return filepath.Dir(exe)
	}
	return filepath.Join(base, "ArenaRecorder")
}

// lenientBackslashes lets people paste Windows paths with single backslashes.
// Inside JSON strings, a backslash only counts as an escape before another
// backslash or a quote; anywhere else it is kept as a literal backslash.
func lenientBackslashes(data []byte) []byte {
	var out strings.Builder
	s := string(data)
	inString := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			out.WriteByte(c)
			continue
		}
		switch c {
		case '"':
			inString = false
			out.WriteByte(c)
		case '\\':
			if i+1 < len(s) && (s[i+1] == '\\' || s[i+1] == '"') {
				out.WriteByte('\\')
				out.WriteByte(s[i+1])
				i++
			} else {
				out.WriteString(`\\`)
			}
		default:
			out.WriteByte(c)
		}
	}
	return []byte(out.String())
}

// LoadConfig reads the config, filling in defaults for anything missing.
// If the file does not exist it is created with the defaults. If settings
// added in a newer version are missing, they are written into the file so
// they can be seen and changed.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, SaveConfig(path, cfg)
	}
	if err != nil {
		return cfg, err
	}
	data = lenientBackslashes(data)
	if err := json.Unmarshal(data, &cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("config.json has a mistake in it (%v), so the defaults are being used", err)
	}
	if cfg.PollIntervalMs < 100 {
		cfg.PollIntervalMs = 100
	}
	if cfg.MaxMatchMinutes < 1 {
		cfg.MaxMatchMinutes = 45
	}
	if cfg.OBS.Port == 0 {
		cfg.OBS.Port = 4455
	}
	if cfg.OBS.Host == "" {
		cfg.OBS.Host = "127.0.0.1"
	}
	if cfg.OBSPath == "" {
		cfg.OBSPath = "auto"
	}
	if cfg.CompNames == nil {
		cfg.CompNames = map[string]string{}
	}
	var present map[string]json.RawMessage
	if json.Unmarshal(data, &present) == nil {
		_, stale := present["shuffleRoundGapSeconds"] // no longer used
		missing := false
		for _, key := range []string{"manageOBS", "obsPath", "startOBSWithWoW", "closeOBSWithWoW", "showNotifications", "compNames", "setupOBSWebSocket", "cleanup", "lowDiskWarningGB", "checkForUpdates", "sharing"} {
			if _, ok := present[key]; !ok {
				missing = true
			}
		}
		if stale || missing {
			_ = SaveConfig(path, cfg)
		}
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
