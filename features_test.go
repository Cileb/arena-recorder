package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Combat logging warning
// ---------------------------------------------------------------------------

func TestCombatLogWarning(t *testing.T) {
	tmp := t.TempDir()
	logs := filepath.Join(tmp, "Logs")
	_ = os.MkdirAll(logs, 0o755)
	old := filepath.Join(logs, "WoWCombatLog-112726_100000.txt")
	_ = os.WriteFile(old, []byte("x\n"), 0o644)
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(old, past, past)

	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.ManageOBS = false
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)

	fp := newFakePlatform()
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = fp
	e.OBSWebSocketPath = ""
	e.processPoll = 50 * time.Millisecond
	e.combatLogGrace = 300 * time.Millisecond
	e.combatLogCheckEvery = 50 * time.Millisecond
	var mu sync.Mutex
	notes := 0
	e.Notify = func(title, body string) {
		mu.Lock()
		notes++
		mu.Unlock()
	}
	e.Start()
	defer e.Shutdown()

	time.Sleep(500 * time.Millisecond)
	if e.Snapshot().CombatLogOff {
		t.Fatal("warned while WoW isn't running")
	}
	fp.set(100, "Wow.exe")
	time.Sleep(150 * time.Millisecond)
	if e.Snapshot().CombatLogOff {
		t.Fatal("warned before the grace period")
	}
	waitFor(t, "warning", 2*time.Second, func() bool { return e.Snapshot().CombatLogOff })

	// /combatlog typed: WoW starts a new file.
	fresh := filepath.Join(logs, "WoWCombatLog-112826_120000.txt")
	_ = os.WriteFile(fresh, []byte("COMBAT_LOG_VERSION\n"), 0o644)
	waitFor(t, "warning cleared", 2*time.Second, func() bool { return !e.Snapshot().CombatLogOff })
	_ = os.Chtimes(fresh, past, past) // as if written during the last session

	// WoW restarts without logging: warned again in the status, but only notified once per session.
	fp.set(100, "")
	time.Sleep(200 * time.Millisecond)
	fp.set(101, "Wow.exe")
	waitFor(t, "warning again", 3*time.Second, func() bool { return e.Snapshot().CombatLogOff })
	mu.Lock()
	n := notes
	mu.Unlock()
	if n != 2 {
		t.Fatalf("notifications: %d, want one per WoW session (2)", n)
	}
}

// ---------------------------------------------------------------------------
// OBS scene check and creation
// ---------------------------------------------------------------------------

type fakeScenes struct {
	mu      sync.Mutex
	current string
	scenes  map[string][]map[string]any // scene -> items
	groups  map[string][]map[string]any
	inputs  map[string]map[string]any // input -> settings
}

func input(name, kind string) map[string]any {
	return map[string]any{"sourceName": name, "sourceType": "OBS_SOURCE_TYPE_INPUT", "inputKind": kind, "sceneItemEnabled": true, "isGroup": nil}
}

func (f *fakeScenes) handle(req string, raw json.RawMessage) (map[string]any, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var d map[string]any
	_ = json.Unmarshal(raw, &d)
	str := func(k string) string { s, _ := d[k].(string); return s }
	switch req {
	case "GetCurrentProgramScene":
		return map[string]any{"currentProgramSceneName": f.current, "sceneName": f.current}, "", true
	case "GetSceneItemList":
		items, ok := f.scenes[str("sceneName")]
		if !ok {
			return nil, "No source was found", true
		}
		return map[string]any{"sceneItems": items}, "", true
	case "GetGroupSceneItemList":
		return map[string]any{"sceneItems": f.groups[str("sceneName")]}, "", true
	case "GetInputSettings":
		return map[string]any{"inputSettings": f.inputs[str("inputName")]}, "", true
	case "GetSceneList":
		var list []map[string]any
		for name := range f.scenes {
			list = append(list, map[string]any{"sceneName": name})
		}
		return map[string]any{"scenes": list}, "", true
	case "CreateScene":
		f.scenes[str("sceneName")] = []map[string]any{}
		return nil, "", true
	case "CreateInput":
		name := str("inputName")
		if _, ok := f.inputs[name]; ok {
			return nil, "An input already exists by that input name.", true
		}
		f.inputs[name], _ = d["inputSettings"].(map[string]any)
		f.scenes[str("sceneName")] = append(f.scenes[str("sceneName")], input(name, str("inputKind")))
		return nil, "", true
	case "CreateSceneItem":
		f.scenes[str("sceneName")] = append(f.scenes[str("sceneName")], input(str("sourceName"), "game_capture"))
		return nil, "", true
	case "SetCurrentProgramScene":
		f.current = str("sceneName")
		return nil, "", true
	}
	return nil, "", false
}

func TestOBSSceneCheck(t *testing.T) {
	tmp := t.TempDir()
	mock := newMockOBS(t, "pw", tmp)
	fs := &fakeScenes{current: "Main", scenes: map[string][]map[string]any{}, groups: map[string][]map[string]any{}, inputs: map[string]map[string]any{}}
	mock.mu.Lock()
	mock.extra = fs.handle
	mock.mu.Unlock()

	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	cfg.SetupOBSWebSocket = false
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: mock.port(), Password: "pw"}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.Start()
	defer e.Shutdown()
	waitFor(t, "connected", 3*time.Second, func() bool { return e.Snapshot().OBS == OBSConnected })

	set := func(fn func()) { fs.mu.Lock(); fn(); fs.mu.Unlock() }
	check := func(want string) SceneCheck {
		t.Helper()
		c := e.CheckOBSScene()
		if c.State != want {
			t.Fatalf("want %s, got %+v", want, c)
		}
		return c
	}

	// Empty scene: nothing shows WoW, and the engine says so after connecting.
	set(func() { fs.scenes["Main"] = []map[string]any{} })
	check("missing")

	// Webcam and a hidden WoW capture: still missing.
	set(func() {
		hidden := input("WoW old", "window_capture")
		hidden["sceneItemEnabled"] = false
		fs.scenes["Main"] = []map[string]any{input("Cam", "dshow_input"), hidden}
		fs.inputs["WoW old"] = map[string]any{"window": "World of Warcraft:waApplication Window:Wow.exe"}
	})
	check("missing")

	// Display capture: fine.
	set(func() { fs.scenes["Main"] = append(fs.scenes["Main"], input("Screen", "monitor_capture")) })
	check("screen")

	// Game capture of WoW inside a nested scene inside a group: best answer wins.
	set(func() {
		fs.scenes["Gameplay"] = []map[string]any{input("WoW", "game_capture")}
		fs.inputs["WoW"] = map[string]any{"capture_mode": "window", "window": "World of Warcraft:waApplication Window:Wow.exe"}
		fs.groups["Layout"] = []map[string]any{{"sourceName": "Gameplay", "sourceType": "OBS_SOURCE_TYPE_SCENE", "inputKind": nil, "sceneItemEnabled": true}}
		fs.scenes["Main"] = append(fs.scenes["Main"], map[string]any{"sourceName": "Layout", "sourceType": "OBS_SOURCE_TYPE_SCENE", "inputKind": nil, "sceneItemEnabled": true, "isGroup": true})
	})
	if c := check("wow"); c.Source != "WoW" {
		t.Fatalf("source: %+v", c)
	}

	// Game capture of something else (window mode): not WoW.
	set(func() {
		fs.scenes["Main"] = []map[string]any{input("Game", "game_capture")}
		fs.inputs["Game"] = map[string]any{"capture_mode": "window", "window": "Valorant:UnrealWindow:VALORANT-Win64-Shipping.exe"}
	})
	check("missing")
	// Default game capture mode is "any fullscreen application".
	set(func() { fs.inputs["Game"] = map[string]any{} })
	check("fullscreen")

	// Create the scene: new scene with a WoW game capture, and OBS switched to it.
	set(func() { fs.scenes["Main"] = []map[string]any{} })
	c, err := e.CreateWoWScene()
	if err != nil || c.State != "wow" || c.Scene != wowSceneName {
		t.Fatalf("create: %+v %v", c, err)
	}
	fs.mu.Lock()
	w := fs.inputs[wowSourceName]["window"]
	fs.mu.Unlock()
	if w != "World of Warcraft:waApplication Window:Wow.exe" {
		t.Fatalf("window setting: %v", w)
	}
	// Doing it again reuses the scene and source.
	if c, err := e.CreateWoWScene(); err != nil || c.State != "wow" {
		t.Fatalf("again: %+v %v", c, err)
	}
	fs.mu.Lock()
	n := len(fs.scenes[wowSceneName])
	fs.mu.Unlock()
	if n != 1 {
		t.Fatalf("scene items after second create: %d", n)
	}
}

func TestSceneWarningOnConnect(t *testing.T) {
	tmp := t.TempDir()
	mock := newMockOBS(t, "pw", tmp)
	fs := &fakeScenes{current: "Main", scenes: map[string][]map[string]any{"Main": {}}, groups: map[string][]map[string]any{}, inputs: map[string]map[string]any{}}
	mock.mu.Lock()
	mock.extra = fs.handle
	mock.mu.Unlock()
	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	cfg.SetupOBSWebSocket = false
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: mock.port(), Password: "pw"}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.Start()
	defer e.Shutdown()
	waitFor(t, "scene warning", 5*time.Second, func() bool { return e.Snapshot().SceneMissing })
	if _, err := e.CreateWoWScene(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "scene warning cleared", 2*time.Second, func() bool { return !e.Snapshot().SceneMissing })
}

func TestWindowExe(t *testing.T) {
	for in, want := range map[string]string{
		"World of Warcraft:waApplication Window:Wow.exe": "Wow.exe",
		"A#3AB:cls:WowClassic.exe":                       "WowClassic.exe",
		"bad":                                            "",
	} {
		if got := windowExe(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if !isWoWWindow("x:y:WowT.exe") || isWoWWindow("x:y:WowVoiceProxy.exe") || isWoWWindow("x:y:obs64.exe") {
		t.Fatal("isWoWWindow")
	}
}

// ---------------------------------------------------------------------------
// Cleanup
// ---------------------------------------------------------------------------

func makeRec(t *testing.T, dir, name string, size int, saved time.Time, result string) RecordingEntry {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return RecordingEntry{Path: p, SavedAt: saved, Bracket: "3v3", Rated: true, Result: result, Size: int64(size)}
}

func names(p CleanupPlan) []string {
	var out []string
	for _, r := range p.Delete {
		out = append(out, filepath.Base(r.Path))
	}
	return out
}

func TestPlanCleanup(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.Local)
	day := 24 * time.Hour
	recs := []RecordingEntry{
		makeRec(t, dir, "a.mkv", 400, now.Add(-40*day), "loss"),
		makeRec(t, dir, "b.mkv", 300, now.Add(-35*day), "win"),
		makeRec(t, dir, "c.mkv", 200, now.Add(-10*day), "loss"),
		makeRec(t, dir, "d.mkv", 100, now.Add(-2*day), ""),
		makeRec(t, dir, "e.mkv", 100, now.Add(-time.Minute), "loss"), // just saved
		{Path: filepath.Join(dir, "gone.mkv"), SavedAt: now.Add(-50 * day)},
	}

	p := PlanCleanup(recs, CleanupConfig{Enabled: false, MaxAgeDays: 1}, now)
	if len(p.Delete) != 0 || p.Count != 5 || p.TotalBytes != 1100 || len(p.Missing) != 1 {
		t.Fatalf("disabled: %+v", p)
	}
	p = PlanCleanup(recs, CleanupConfig{Enabled: true, MaxAgeDays: 30}, now)
	if fmt.Sprint(names(p)) != "[a.mkv b.mkv]" || p.FreeBytes != 700 {
		t.Fatalf("age: %v %d", names(p), p.FreeBytes)
	}
	p = PlanCleanup(recs, CleanupConfig{Enabled: true, MaxAgeDays: 30, KeepWins: true}, now)
	if fmt.Sprint(names(p)) != "[a.mkv]" {
		t.Fatalf("keep wins: %v", names(p))
	}
	// Size: 1100 bytes total, limit 500: oldest go first until under, the just-saved one never.
	p = PlanCleanup(recs, CleanupConfig{Enabled: true, MaxTotalGB: 500 / 1e9}, now)
	if fmt.Sprint(names(p)) != "[a.mkv b.mkv]" {
		t.Fatalf("size: %v", names(p))
	}
	p = PlanCleanup(recs, CleanupConfig{Enabled: true, MaxTotalGB: 500 / 1e9, KeepWins: true}, now)
	if fmt.Sprint(names(p)) != "[a.mkv c.mkv]" {
		t.Fatalf("size keep wins: %v", names(p))
	}
	// Both limits together.
	p = PlanCleanup(recs, CleanupConfig{Enabled: true, MaxAgeDays: 30, MaxTotalGB: 300 / 1e9}, now)
	if fmt.Sprint(names(p)) != "[a.mkv b.mkv c.mkv]" {
		t.Fatalf("both: %v", names(p))
	}
}

func TestLedgerImport(t *testing.T) {
	dir := t.TempDir()
	files := map[string]bool{ // name -> should be picked up
		"2026-11-28_14-28-02_3v3_RMP vs Cupid_loss.mp4":      true,
		"2026-11-28_19-14-30_Rated-Solo-Shuffle.mkv":         true,
		"2026-11-27_20-00-00_2v2_RM vs WL_win_2.mkv":         true,
		"2026-11-27_21-00-00_Skirmish-2v2.mkv":               true,
		"2026-11-28 19-14-30.mkv":                            false, // OBS's own naming
		"2026-11-28_19-14-30_Valorant ranked.mkv":            false, // not a bracket
		"Replay 2026-11-28_19-14-30_3v3.mkv":                 false,
		"2026-11-28_14-28-02_3v3_RMP vs Cupid_loss.mp4.part": false,
		"notes.txt": false,
	}
	for n := range files {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("v"), 0o644)
	}
	l := OpenLedger(filepath.Join(t.TempDir(), "recordings.json"))
	if n := l.ImportFolder(dir); n != 4 {
		t.Fatalf("imported %d", n)
	}
	got := map[string]RecordingEntry{}
	for _, r := range l.Entries() {
		got[filepath.Base(r.Path)] = r
	}
	for n, want := range files {
		if _, ok := got[n]; ok != want {
			t.Errorf("%s: imported=%v", n, ok)
		}
	}
	r := got["2026-11-28_14-28-02_3v3_RMP vs Cupid_loss.mp4"]
	if r.Bracket != "3v3" || r.Matchup != "RMP vs Cupid" || r.Result != "loss" || r.SavedAt.Hour() != 14 {
		t.Fatalf("parsed: %+v", r)
	}
	if r := got["2026-11-27_20-00-00_2v2_RM vs WL_win_2.mkv"]; r.Result != "win" || r.Matchup != "RM vs WL" {
		t.Fatalf("parsed _2: %+v", r)
	}
	if r := got["2026-11-27_21-00-00_Skirmish-2v2.mkv"]; r.Rated {
		t.Fatal("skirmish counted as rated")
	}
	// Only once per folder, and it survives a reload.
	if n := l.ImportFolder(dir); n != 0 {
		t.Fatal("imported twice")
	}
	if len(OpenLedger(l.path).Entries()) != 4 {
		t.Fatal("not saved")
	}
}

// End to end: the engine deletes old recordings it saved, and nothing else.
func TestCleanupDeletesOnlyOwnRecordings(t *testing.T) {
	tmp := t.TempDir()
	videos := filepath.Join(tmp, "videos")
	_ = os.MkdirAll(videos, 0o755)
	old := time.Now().AddDate(0, 0, -45)
	mine := makeRec(t, videos, "2026-10-01_20-00-00_3v3_old.mkv", 10, old, "loss")
	other := filepath.Join(videos, "my holiday video.mkv")
	_ = os.WriteFile(other, []byte("keep"), 0o644)
	_ = os.Chtimes(other, old, old)

	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	cfg.Cleanup = CleanupConfig{Enabled: true, MaxAgeDays: 30}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	l := OpenLedger(filepath.Join(tmp, "recordings.json"))
	l.Add(mine)

	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.Start()
	defer e.Shutdown()
	waitFor(t, "old recording deleted", 3*time.Second, func() bool { _, err := os.Stat(mine.Path); return os.IsNotExist(err) })
	if _, err := os.Stat(other); err != nil {
		t.Fatal("deleted a file Arena Recorder didn't make")
	}
	waitFor(t, "status", time.Second, func() bool { return e.Snapshot().LastCleanup != "" })
	if len(OpenLedger(filepath.Join(tmp, "recordings.json")).Entries()) != 0 {
		t.Fatal("ledger still lists the deleted file")
	}
}

// A recording made through the engine lands in the ledger.
func TestRecordingAddedToLedger(t *testing.T) {
	tmp := t.TempDir()
	videos := filepath.Join(tmp, "videos")
	logs := filepath.Join(tmp, "Logs")
	_ = os.MkdirAll(videos, 0o755)
	_ = os.MkdirAll(logs, 0o755)
	mock := newMockOBS(t, "pw", videos)
	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.ManageOBS = false
	cfg.SetupOBSWebSocket = false
	cfg.StopDelaySeconds = 0
	cfg.PollIntervalMs = 100
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: mock.port(), Password: "pw"}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	lf := filepath.Join(logs, "WoWCombatLog-1.txt")
	appendLine(t, lf, ts+"COMBAT_LOG_VERSION,22")
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.Start()
	defer e.Shutdown()
	waitFor(t, "connected", 3*time.Second, func() bool { return e.Snapshot().OBS == OBSConnected })
	time.Sleep(300 * time.Millisecond)
	appendLine(t, lf, "ARENA_MATCH_START,980,42,3v3,1")
	waitFor(t, "recording", 2*time.Second, mock.isRecording)
	appendLine(t, lf, "ARENA_MATCH_END,1,120,1500,1500")
	waitFor(t, "in ledger", 5*time.Second, func() bool { return len(e.ledger.Entries()) == 1 })
	r := e.ledger.Entries()[0]
	if r.Bracket != "3v3" || filepath.Dir(r.Path) != videos || r.Size == 0 {
		t.Fatalf("entry: %+v", r)
	}
}

// ---------------------------------------------------------------------------
// Updates
// ---------------------------------------------------------------------------

func TestVersions(t *testing.T) {
	cases := []struct {
		a, b  string
		newer bool
	}{
		{"1.0.1", "1.0.0", true}, {"v1.1", "1.0.9", true}, {"2.0.0", "1.9.9", true},
		{"1.0.0", "1.0.0", false}, {"1.0.0", "1.0.1", false}, {"1.10.0", "1.9.0", true},
		{"1.0.0", "dev", false}, {"garbage", "1.0.0", false}, {"1.2.0-beta", "1.1.0", true},
	}
	for _, c := range cases {
		if got := isNewer(c.a, c.b); got != c.newer {
			t.Errorf("isNewer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

type fakeGitHub struct {
	srv       *httptest.Server
	tag       string
	exe       []byte
	sha       string
	noShaFile bool
}

func newFakeGitHub(t *testing.T, tag string, exe []byte) *fakeGitHub {
	g := &fakeGitHub{tag: tag, exe: exe}
	sum := sha256.Sum256(exe)
	g.sha = hex.EncodeToString(sum[:]) + "  ArenaRecorder.exe\n"
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/me/arena/releases/latest":
			assets := []map[string]string{{"name": "ArenaRecorder.exe", "browser_download_url": g.srv.URL + "/dl/exe"}}
			if !g.noShaFile {
				assets = append(assets, map[string]string{"name": "ArenaRecorder.exe.sha256", "browser_download_url": g.srv.URL + "/dl/sha"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": g.tag, "body": "- Faster\n- Better", "html_url": "https://example/rel", "assets": assets})
		case "/dl/exe":
			_, _ = w.Write(g.exe)
		case "/dl/sha":
			_, _ = w.Write([]byte(g.sha))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func TestUpdaterDownload(t *testing.T) {
	exe := append([]byte("MZ"), make([]byte, 1000)...)
	g := newFakeGitHub(t, "v1.2.0", exe)
	u := &Updater{Repo: "me/arena", APIBase: g.srv.URL}
	r, err := u.Latest(t.Context())
	if err != nil || r.Version != "1.2.0" || r.Notes == "" {
		t.Fatalf("latest: %+v %v", r, err)
	}
	dir := t.TempDir()
	p, err := u.Download(t.Context(), r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); len(b) != len(exe) {
		t.Fatal("wrong file")
	}

	// Tampered download: rejected and removed.
	g.sha = "0000000000000000000000000000000000000000000000000000000000000000 x"
	if _, err := u.Download(t.Context(), r, dir); err == nil {
		t.Fatal("accepted a file that doesn't match the checksum")
	}
	if _, err := os.Stat(filepath.Join(dir, "ArenaRecorder.exe.new")); !os.IsNotExist(err) {
		t.Fatal("bad download left behind")
	}
	// Not a Windows program.
	g.exe = []byte("<html>")
	sum := sha256.Sum256(g.exe)
	g.sha = hex.EncodeToString(sum[:])
	if _, err := u.Download(t.Context(), r, dir); err == nil {
		t.Fatal("accepted a non-exe")
	}
	// No checksum published.
	g.noShaFile = true
	r, _ = u.Latest(t.Context())
	if _, err := u.Download(t.Context(), r, dir); err == nil {
		t.Fatal("installed without a checksum")
	}
}

func TestSwapExe(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "ArenaRecorder.exe")
	nw := filepath.Join(dir, "ArenaRecorder.exe.new")
	_ = os.WriteFile(cur, []byte("old"), 0o755)
	_ = os.WriteFile(nw, []byte("new"), 0o755)
	if err := SwapExe(cur, nw); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cur); string(b) != "new" {
		t.Fatal("not swapped")
	}
	if err := RestoreExe(cur); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cur); string(b) != "old" {
		t.Fatal("not restored")
	}
	_ = os.WriteFile(nw, []byte("new"), 0o755)
	_ = SwapExe(cur, nw)
	RemoveOldExe(cur)
	if _, err := os.Stat(cur + ".old"); !os.IsNotExist(err) {
		t.Fatal(".old not removed")
	}
}

func TestUpdateManager(t *testing.T) {
	oldV, oldRepo := version, updateRepo
	version, updateRepo = "1.0.0", "me/arena"
	defer func() { version, updateRepo = oldV, oldRepo }()

	exe := append([]byte("MZ"), make([]byte, 100)...)
	g := newFakeGitHub(t, "v1.1.0", exe)
	tmp := t.TempDir()
	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	var mu sync.Mutex
	var notes []string
	e.Notify = func(title, body string) { mu.Lock(); notes = append(notes, title); mu.Unlock() }
	e.Start()
	defer e.Shutdown()

	exePath := filepath.Join(tmp, "app", "ArenaRecorder.exe")
	_ = os.MkdirAll(filepath.Dir(exePath), 0o755)
	_ = os.WriteFile(exePath, []byte("MZold"), 0o755)
	m := NewUpdateManager(e, NewLogger(""), exePath)
	m.u.APIBase = g.srv.URL
	restarted := ""
	m.Restart = func(p string) error { restarted = p; return nil }

	m.Check(false)
	m.Check(true)
	st := m.State()
	if st.Available == nil || st.Available.Version != "1.1.0" || st.Error != "" {
		t.Fatalf("state: %+v", st)
	}
	mu.Lock()
	n := 0
	for _, s := range notes {
		if s == "Update available" {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Fatalf("update notifications: %d", n)
	}

	// Not while recording.
	e.update(func(s *Status) { s.Recording = true })
	if err := m.Install(); err == nil {
		t.Fatal("installed mid-match")
	}
	e.update(func(s *Status) { s.Recording = false })

	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exePath); len(b) != len(exe) || restarted != exePath {
		t.Fatal("not installed")
	}

	// New version won't start: the old one is put back.
	_ = os.WriteFile(exePath, []byte("MZold"), 0o755)
	m.Restart = func(string) error { return fmt.Errorf("boom") }
	m.mu.Lock()
	m.st.Installing = false
	m.mu.Unlock()
	if err := m.Install(); err == nil {
		t.Fatal("expected failure")
	}
	if b, _ := os.ReadFile(exePath); string(b) != "MZold" {
		t.Fatal("old version not restored")
	}

	// Already up to date.
	g.tag = "v1.0.0"
	m.Check(true)
	if m.State().Available != nil {
		t.Fatal("offered the same version")
	}
}
