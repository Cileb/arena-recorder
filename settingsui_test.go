package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestUI(t *testing.T) (*Engine, *SettingsUI, string, string) {
	t.Helper()
	tmp := t.TempDir()
	logs := filepath.Join(tmp, "Logs")
	_ = os.MkdirAll(logs, 0o755)
	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.OBS.Port = 1
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = newFakePlatform()
	e.processPoll = time.Hour
	e.Start()
	t.Cleanup(e.Shutdown)
	ui, err := NewSettingsUI(e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ui.Close)
	startup := false
	ui.GetStartup = func() bool { return startup }
	ui.SetStartup = func(v bool) error { startup = v; return nil }
	return e, ui, configPath, logs
}

func call(t *testing.T, ui *SettingsUI, method, path string, body any, mod func(*http.Request)) (int, map[string]any) {
	t.Helper()
	u, _ := url.Parse(ui.URL())
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+u.Host+path, rd)
	req.Header.Set("X-Token", ui.token)
	if mod != nil {
		mod(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

func TestSettingsSecurity(t *testing.T) {
	_, ui, _, _ := newTestUI(t)
	u, _ := url.Parse(ui.URL())

	// The page needs the token.
	resp, _ := http.Get("http://" + u.Host + "/")
	if resp.StatusCode != 403 {
		t.Fatalf("page without token: %d", resp.StatusCode)
	}
	resp, _ = http.Get(ui.URL())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Arena Recorder") {
		t.Fatalf("page with token: %d", resp.StatusCode)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("CSP missing: %q", csp)
	}

	// API without the token, with the wrong host, or from another site's page: refused.
	if code, _ := call(t, ui, "GET", "/api/settings", nil, func(r *http.Request) { r.Header.Del("X-Token") }); code != 403 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call(t, ui, "GET", "/api/settings", nil, func(r *http.Request) { r.Host = "evil.example:1234" }); code != 403 {
		t.Fatalf("wrong host: %d", code)
	}
	if code, _ := call(t, ui, "POST", "/api/settings", map[string]any{}, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); code != 403 {
		t.Fatalf("foreign origin: %d", code)
	}
	// Server only listens on loopback.
	if !strings.HasPrefix(u.Host, "127.0.0.1:") {
		t.Fatalf("not loopback: %s", u.Host)
	}
}

func TestSettingsLoadAndSave(t *testing.T) {
	e, ui, configPath, logs := newTestUI(t)

	code, got := call(t, ui, "GET", "/api/settings", nil, nil)
	if code != 200 {
		t.Fatalf("GET: %d", code)
	}
	cfgMap := got["config"].(map[string]any)
	if cfgMap["wowLogsFolder"] != logs || got["startWithWindows"] != false || len(got["builtinComps"].([]any)) < 10 {
		t.Fatalf("GET payload: %v", got)
	}
	det := got["detected"].(map[string]any)
	if det["obsPath"] == "" || det["canManageOBS"] != true {
		t.Fatalf("detected: %v", det)
	}

	// Invalid settings come back with per-setting messages and aren't saved.
	cfg := DefaultConfig()
	cfg.WowLogsFolder = filepath.Join(logs, "nope")
	cfg.StopDelaySeconds = 500
	cfg.OBS.Port = 70000
	cfg.CompNames = map[string]string{"RMD": "Rogue + Wizard", "": "Rogue + Mage"}
	_, res := call(t, ui, "POST", "/api/settings", map[string]any{"config": cfg}, nil)
	errs, _ := res["errors"].(map[string]any)
	for _, k := range []string{"wowLogsFolder", "stopDelaySeconds", "obs.port", "compNames.RMD", "compNames."} {
		if _, ok := errs[k]; !ok {
			t.Errorf("expected error for %s, got %v", k, errs)
		}
	}
	before, _ := os.ReadFile(configPath)
	if strings.Contains(string(before), "Wizard") {
		t.Fatal("invalid settings were saved")
	}

	// Valid settings are saved and take effect straight away.
	cfg = DefaultConfig()
	cfg.WowLogsFolder = `"` + logs + `"` // pasted with quotes
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: 4456, Password: "secret"}
	cfg.StopDelaySeconds = 8
	cfg.CompNames = map[string]string{"RM Pres": "Rogue + Mage + Evoker healer", "  ": ""}
	tr := true
	_, res = call(t, ui, "POST", "/api/settings", map[string]any{"config": cfg, "startWithWindows": tr}, nil)
	if res["ok"] != true {
		t.Fatalf("save failed: %v", res)
	}
	saved, err := LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.StopDelaySeconds != 8 || saved.OBS.Password != "secret" || saved.WowLogsFolder != logs || saved.CompNames["RM Pres"] == "" || len(saved.CompNames) != 1 {
		t.Fatalf("saved: %+v", saved)
	}
	if live := e.Config(); live.StopDelaySeconds != 8 || live.OBS.Port != 4456 {
		t.Fatalf("not applied: %+v", live)
	}
	if got := e.namer.Name(team(261, 63, 1468)); got != "RM Pres" {
		t.Fatalf("custom comp not active: %q", got)
	}
	if !ui.GetStartup() {
		t.Fatal("start with Windows not set")
	}
}

func TestSettingsChecks(t *testing.T) {
	_, ui, _, logs := newTestUI(t)
	_, r := call(t, ui, "POST", "/api/check", map[string]string{"kind": "comp", "value": "rogue + mage + priest healer"}, nil)
	if r["ok"] != true || r["message"] != "Matches Rogue + Mage + Priest healer" {
		t.Fatalf("comp: %v", r)
	}
	_, r = call(t, ui, "POST", "/api/check", map[string]string{"kind": "comp", "value": "Rogue + Wizard"}, nil)
	if r["ok"] != false {
		t.Fatalf("bad comp: %v", r)
	}
	_, r = call(t, ui, "POST", "/api/check", map[string]string{"kind": "logsFolder", "value": logs}, nil)
	if r["ok"] != true || !strings.Contains(r["message"].(string), "no combat logs") {
		t.Fatalf("empty logs folder: %v", r)
	}
	_ = os.WriteFile(filepath.Join(logs, "WoWCombatLog-1.txt"), []byte("x"), 0o644)
	_, r = call(t, ui, "POST", "/api/check", map[string]string{"kind": "logsFolder", "value": logs}, nil)
	if r["ok"] != true || r["message"] != "Found it." {
		t.Fatalf("logs folder: %v", r)
	}
	_, r = call(t, ui, "POST", "/api/check", map[string]string{"kind": "logsFolder", "value": filepath.Join(logs, "x")}, nil)
	if r["ok"] != false {
		t.Fatalf("missing folder: %v", r)
	}
	code, st := call(t, ui, "GET", "/api/status", nil, nil)
	if code != 200 || st["obs"] == nil {
		t.Fatalf("status: %d %v", code, st)
	}
}

func TestSettingsNewEndpoints(t *testing.T) {
	e, ui, _, _ := newTestUI(t)

	// Setup check: OBS found, not connected yet, logs folder found.
	_, r := call(t, ui, "GET", "/api/checklist", nil, nil)
	items, _ := r["items"].([]any)
	got := map[string]string{}
	for _, it := range items {
		m := it.(map[string]any)
		got[m["id"].(string)] = m["state"].(string)
	}
	if got["obs"] != "ok" || got["logs"] != "ok" || got["scene"] != "wait" || got["combatlog"] != "wait" || got["disk"] != "wait" {
		t.Fatalf("checklist: %v", got)
	}
	// Without OBS there's no scene to create.
	_, r = call(t, ui, "POST", "/api/obs/create-scene", map[string]any{}, nil)
	if r["ok"] != false || r["message"] == "" {
		t.Fatalf("create scene without OBS: %v", r)
	}

	// Cleanup preview with recordings in the ledger.
	dir := t.TempDir()
	e.ledger.Add(makeRec(t, dir, "a.mkv", 2000, time.Now().AddDate(0, 0, -40), "loss"))
	e.ledger.Add(makeRec(t, dir, "b.mkv", 1000, time.Now().AddDate(0, 0, -1), "win"))
	_, r = call(t, ui, "POST", "/api/cleanup/preview", CleanupConfig{Enabled: true, MaxAgeDays: 30}, nil)
	if r["count"] != float64(2) || r["deleteCount"] != float64(1) {
		t.Fatalf("preview: %v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.mkv")); err != nil {
		t.Fatal("the preview deleted something")
	}

	// Cleanup on with no limits: refused.
	_, r = call(t, ui, "GET", "/api/settings", nil, nil)
	cfg := r["config"].(map[string]any)
	cfg["cleanup"] = map[string]any{"enabled": true, "maxAgeDays": 0, "maxTotalGB": 0, "keepWins": false}
	_, r = call(t, ui, "POST", "/api/settings", map[string]any{"config": cfg}, nil)
	if r["ok"] != false {
		t.Fatalf("accepted cleanup with no limits: %v", r)
	}
	// Saving real limits applies them: the old recording goes.
	cfg["cleanup"] = map[string]any{"enabled": true, "maxAgeDays": 30, "maxTotalGB": 0, "keepWins": true}
	_, r = call(t, ui, "POST", "/api/settings", map[string]any{"config": cfg}, nil)
	if r["ok"] != true {
		t.Fatalf("save: %v", r)
	}
	waitFor(t, "cleanup after save", 3*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(dir, "a.mkv"))
		return os.IsNotExist(err)
	})
	if _, err := os.Stat(filepath.Join(dir, "b.mkv")); err != nil {
		t.Fatal("deleted a recent recording")
	}

	// Updates: this build isn't set up to update.
	_, r = call(t, ui, "GET", "/api/update", nil, nil)
	if r["enabled"] != false || r["current"] != version {
		t.Fatalf("update: %v", r)
	}
}
