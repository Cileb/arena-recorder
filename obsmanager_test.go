package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakePlatform struct {
	mu       sync.Mutex
	procs    map[int]string
	nextPID  int
	launches int
	closes   []int
	findErr  error
}

func newFakePlatform() *fakePlatform {
	return &fakePlatform{procs: map[int]string{4: "System", 900: "explorer.exe"}, nextPID: 5000}
}

func (f *fakePlatform) ProcessNames() (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]string{}
	for k, v := range f.procs {
		out[k] = v
	}
	return out, nil
}

func (f *fakePlatform) FindOBS(setting string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return "", f.findErr
	}
	return `C:\Program Files\obs-studio\bin\64bit\obs64.exe`, nil
}

func (f *fakePlatform) LaunchOBS(path string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextPID++
	f.procs[f.nextPID] = "obs64.exe"
	f.launches++
	return f.nextPID, nil
}

func (f *fakePlatform) CloseProcess(pid int, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.procs, pid)
	f.closes = append(f.closes, pid)
	return nil
}

func (f *fakePlatform) set(pid int, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == "" {
		delete(f.procs, pid)
	} else {
		f.procs[pid] = name
	}
}

func (f *fakePlatform) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launches, len(f.closes)
}

func (f *fakePlatform) obsRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.procs {
		if isOBSProcess(n) {
			return true
		}
	}
	return false
}

func TestProcessNameMatching(t *testing.T) {
	for _, n := range []string{"Wow.exe", "WowClassic.exe", "WowT.exe", "WowB.exe", "wow.exe", "Wow-64.exe"} {
		if !isWoWProcess(n) {
			t.Errorf("%s should count as WoW", n)
		}
	}
	for _, n := range []string{"WoW Arena Logs.exe", "WowVoiceProxy.exe", "Battle.net.exe", "Agent.exe", "wowup.exe.bak"} {
		if isWoWProcess(n) {
			t.Errorf("%s should not count as WoW", n)
		}
	}
	if !isOBSProcess("obs64.exe") || isOBSProcess("obs-browser-page.exe") {
		t.Error("OBS matching")
	}
}

func TestFindOBSIn(t *testing.T) {
	have := map[string]bool{`C:\Program Files\obs-studio\bin\64bit\obs64.exe`: true, `D:\Apps\OBS\bin\64bit\obs64.exe`: true}
	exists := func(p string) bool { return have[p] }
	got, err := findOBSIn("auto", []string{`C:\nope\obs64.exe`, `C:\Program Files\obs-studio\bin\64bit\obs64.exe`}, exists)
	if err != nil || got != `C:\Program Files\obs-studio\bin\64bit\obs64.exe` {
		t.Fatal(got, err)
	}
	if _, err := findOBSIn("auto", []string{`C:\nope\obs64.exe`}, exists); err == nil {
		t.Fatal("should fail when not found")
	}
	got, err = findOBSIn(`D:\Apps\OBS\bin\64bit\obs64.exe`, nil, exists)
	if err != nil || got != `D:\Apps\OBS\bin\64bit\obs64.exe` {
		t.Fatal(got, err)
	}
}

func TestLenientBackslashes(t *testing.T) {
	raw := `{"wowLogsFolder": "D:\Games\Blizzard\World of Warcraft\World of Warcraft\_retail_\Logs", "obsPath": "C:\\Program Files\\obs-studio", "obs": {"password": "a\"b\tc"}}`
	var cfg Config
	if err := json.Unmarshal(lenientBackslashes([]byte(raw)), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.WowLogsFolder != `D:\Games\Blizzard\World of Warcraft\World of Warcraft\_retail_\Logs` {
		t.Fatalf("single backslashes: %q", cfg.WowLogsFolder)
	}
	if cfg.OBSPath != `C:\Program Files\obs-studio` {
		t.Fatalf("double backslashes: %q", cfg.OBSPath)
	}
	if cfg.OBS.Password != `a"b\tc` {
		t.Fatalf("password: %q", cfg.OBS.Password)
	}
}

func TestLoadConfigAddsNewKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	old := `{"wowLogsFolder": "D:/Games/Logs", "obs": {"host": "127.0.0.1", "port": 4455, "password": "pw"}, "showNotifications": false, "shuffleRoundGapSeconds": 60}`
	_ = os.WriteFile(p, []byte(old), 0o644)
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WowLogsFolder != "D:/Games/Logs" || cfg.OBS.Password != "pw" || cfg.ShowNotifications || !cfg.ManageOBS {
		t.Fatalf("%+v", cfg)
	}
	var m map[string]any
	data, _ := os.ReadFile(p)
	_ = json.Unmarshal(data, &m)
	for _, k := range []string{"manageOBS", "obsPath", "startOBSWithWoW", "closeOBSWithWoW"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("%s not written to config", k)
		}
	}
	if _, ok := m["shuffleRoundGapSeconds"]; ok {
		t.Fatal("old shuffle setting should be removed")
	}
	if m["wowLogsFolder"] != "D:/Games/Logs" || m["showNotifications"] != false {
		t.Fatalf("user values changed: %v", m)
	}
}

func TestSearchForNestedWowLogs(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, "Games", "Blizzard", "World of Warcraft", "World of Warcraft", "_retail_", "Logs")
	_ = os.MkdirAll(logs, 0o755)
	_ = os.MkdirAll(filepath.Join(root, "Games", "Blizzard", "World of Warcraft", "Hearthstone"), 0o755)
	if got := searchForWowLogs([]string{root}, 5, 4000); got != logs {
		t.Fatalf("got %q", got)
	}
}

// OBS management end to end, with a fake process list and the mock OBS server.
func TestManageOBS(t *testing.T) {
	tmp := t.TempDir()
	logs := filepath.Join(tmp, "Logs")
	_ = os.MkdirAll(logs, 0o755)
	mock := newMockOBS(t, "pw", tmp)
	fp := newFakePlatform()

	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: 1, Password: "not used"} // overridden by OBS's own settings
	cfg.StopDelaySeconds = 1
	cfg.PollIntervalMs = 100
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)

	// OBS's own settings: server off, with the password the mock expects.
	// Arena Recorder should turn the server on, keep the password and use it.
	wsPath := filepath.Join(tmp, "obs-websocket", "config.json")
	_ = os.MkdirAll(filepath.Dir(wsPath), 0o755)
	_ = os.WriteFile(wsPath, []byte(fmt.Sprintf(`{"first_load":false,"server_enabled":false,"server_port":%d,"auth_required":true,"server_password":"pw","alerts_enabled":true}`, mock.port())), 0o644)

	e := NewEngine(configPath, NewLogger(""))
	e.Platform = fp
	e.OBSWebSocketPath = wsPath
	e.processPoll = 100 * time.Millisecond
	e.Start()

	waitFor(t, "server turned on", 2*time.Second, func() bool { return ReadOBSWebSocketSettings(wsPath).Enabled })
	if s := ReadOBSWebSocketSettings(wsPath); s.Password != "pw" || s.Port != mock.port() {
		t.Fatalf("OBS settings changed: %+v", s)
	}

	// WoW not running: OBS is not started.
	time.Sleep(400 * time.Millisecond)
	if l, _ := fp.counts(); l != 0 {
		t.Fatal("OBS started before WoW")
	}
	if s := e.Snapshot(); s.WowRunning || !s.ManageOBS {
		t.Fatalf("status: %+v", s)
	}

	// WoW starts -> OBS launched once.
	fp.set(7000, "Wow.exe")
	waitFor(t, "OBS launched", 2*time.Second, func() bool { l, _ := fp.counts(); return l == 1 })
	time.Sleep(400 * time.Millisecond)
	if l, _ := fp.counts(); l != 1 {
		t.Fatal("OBS launched more than once")
	}
	waitFor(t, "status shows WoW", time.Second, func() bool { return e.Snapshot().WowRunning })

	// A match is recording when WoW closes -> recording stopped, then OBS closed.
	waitFor(t, "connected", 6*time.Second, func() bool { return e.Snapshot().OBS == OBSConnected })
	logFile := filepath.Join(logs, "WoWCombatLog-1.txt")
	appendLine(t, logFile, "ZONE_CHANGE,1,\"x\",0")
	time.Sleep(300 * time.Millisecond)
	appendLine(t, logFile, "ARENA_MATCH_START,2547,33,3v3,1")
	waitFor(t, "recording", 2*time.Second, mock.isRecording)
	fp.set(7000, "")
	waitFor(t, "recording stopped", 2*time.Second, func() bool { return !mock.isRecording() })
	waitFor(t, "OBS closed", 2*time.Second, func() bool { _, c := fp.counts(); return c == 1 })
	if fp.obsRunning() {
		t.Fatal("our OBS should be closed")
	}

	// OBS the user opened themselves: not launched again, and not closed with WoW.
	fp.set(8000, "obs64.exe")
	fp.set(7001, "Wow.exe")
	time.Sleep(500 * time.Millisecond)
	if l, _ := fp.counts(); l != 1 {
		t.Fatal("should not launch a second OBS")
	}
	fp.set(7001, "")
	time.Sleep(500 * time.Millisecond)
	if _, c := fp.counts(); c != 1 {
		t.Fatal("must not close an OBS the user opened")
	}
	fp.set(8000, "")

	// Close-with-WoW turned off: OBS stays open after WoW closes.
	e.SetCloseOBSWithWoW(false)
	fp.set(7002, "Wow.exe")
	waitFor(t, "OBS launched again", 2*time.Second, func() bool { l, _ := fp.counts(); return l == 2 })
	fp.set(7002, "")
	time.Sleep(500 * time.Millisecond)
	if _, c := fp.counts(); c != 1 || !fp.obsRunning() {
		t.Fatal("OBS should stay open when close-with-WoW is off")
	}

	// User closes OBS themselves -> we forget it, and start a new one next WoW launch.
	for pid, n := range func() map[int]string { m, _ := fp.ProcessNames(); return m }() {
		if n == "obs64.exe" {
			fp.set(pid, "")
		}
	}
	time.Sleep(400 * time.Millisecond)
	fp.set(7003, "Wow.exe")
	waitFor(t, "OBS launched third time", 2*time.Second, func() bool { l, _ := fp.counts(); return l == 3 })

	// Management off: nothing launched on the next WoW start.
	e.SetCloseOBSWithWoW(true)
	e.SetManageOBS(false)
	fp.set(7003, "")
	time.Sleep(400 * time.Millisecond)
	if _, c := fp.counts(); c != 1 {
		t.Fatal("management off: should not close")
	}
	fp.set(7004, "Wow.exe")
	time.Sleep(500 * time.Millisecond)
	if l, _ := fp.counts(); l != 3 {
		t.Fatal("management off: should not launch")
	}

	// Turning it back on while WoW runs: OBS is already running (ours from before), so nothing new.
	e.SetManageOBS(true)
	time.Sleep(400 * time.Millisecond)
	if l, _ := fp.counts(); l != 3 {
		t.Fatal("OBS already running: should not launch")
	}

	// Quit: closes the OBS we started.
	e.Shutdown()
	if fp.obsRunning() {
		t.Fatal("quitting should close the OBS we started")
	}
}

func TestStartOBSWithApp(t *testing.T) {
	tmp := t.TempDir()
	fp := newFakePlatform()
	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.StartOBSWithWoW = false
	cfg.OBS.Port = 1 // nothing listening
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = fp
	e.processPoll = 100 * time.Millisecond
	e.Start()
	waitFor(t, "OBS launched at startup", 2*time.Second, func() bool { l, _ := fp.counts(); return l == 1 })

	// Can't find OBS -> error shown in status, no crash.
	fp2 := newFakePlatform()
	fp2.findErr = os.ErrNotExist
	e2 := NewEngine(configPath, NewLogger(""))
	e2.Platform = fp2
	e2.processPoll = 100 * time.Millisecond
	e2.Start()
	waitFor(t, "launch error in status", 2*time.Second, func() bool { return e2.Snapshot().OBSLaunchErr != "" })
}
