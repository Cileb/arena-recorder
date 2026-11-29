package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestServeUI2 serves the settings page with OBS connected (scene missing),
// WoW running, recordings saved and an update available. UI2_URL_FILE=path.
func TestServeUI2(t *testing.T) {
	out := os.Getenv("UI2_URL_FILE")
	if out == "" {
		t.Skip("set UI2_URL_FILE")
	}
	oldV, oldRepo := version, updateRepo
	version, updateRepo = "1.0.0", "me/arena"
	defer func() { version, updateRepo = oldV, oldRepo }()

	tmp := t.TempDir()
	logs := filepath.Join(tmp, "World of Warcraft", "_retail_", "Logs")
	videos := filepath.Join(tmp, "Videos")
	_ = os.MkdirAll(logs, 0o755)
	_ = os.MkdirAll(videos, 0o755)
	mock := newMockOBS(t, "pw", videos)
	fs := &fakeScenes{current: "Scene", scenes: map[string][]map[string]any{"Scene": {input("Mic/Aux", "wasapi_input_capture")}}, groups: map[string][]map[string]any{}, inputs: map[string]map[string]any{}}
	mock.extra = fs.handle

	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.SetupOBSWebSocket = false
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: mock.port(), Password: "pw"}
	cfg.Cleanup = CleanupConfig{Enabled: false, MaxAgeDays: 30}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)

	l := OpenLedger(filepath.Join(tmp, "recordings.json"))
	for i := 0; i < 14; i++ {
		l.Add(makeRec(t, videos, filepath.Base(filepath.Join(videos, time.Now().AddDate(0, 0, -i*4).Format("2006-01-02_15-04-05")+"_3v3.mkv")), 1000+i, time.Now().AddDate(0, 0, -i*4), "loss"))
	}

	fp := newFakePlatform()
	fp.set(4242, "Wow.exe")
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = fp
	e.OBSWebSocketPath = ""
	e.ledger = l
	e.Start()
	time.Sleep(300 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(logs, "WoWCombatLog-112926_130000.txt"), []byte("x"), 0o644)

	g := newFakeGitHub(t, "v1.1.0", append([]byte("MZ"), make([]byte, 10)...))
	um := NewUpdateManager(e, NewLogger(""), filepath.Join(tmp, "ArenaRecorder.exe"))
	um.u.APIBase = g.srv.URL
	um.Check(true)

	ui, err := NewSettingsUI(e)
	if err != nil {
		t.Fatal(err)
	}
	ui.Updates = um
	on := true
	ui.GetStartup = func() bool { return on }
	ui.SetStartup = func(v bool) error { on = v; return nil }
	_ = os.WriteFile(out, []byte(ui.URL()), 0o644)
	time.Sleep(120 * time.Second)
}
