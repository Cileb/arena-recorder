package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readRaw(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPrepareOBSWebSocket(t *testing.T) {
	dir := t.TempDir()

	// No file yet (OBS never opened): created, server on, random password.
	p := filepath.Join(dir, "a", "config.json")
	s, changed, err := PrepareOBSWebSocket(p)
	if err != nil || !changed || !s.Enabled || len(s.Password) != 20 || s.Port != 4455 {
		t.Fatalf("new: %+v %v %v", s, changed, err)
	}
	m := readRaw(t, p)
	if m["first_load"] != false || m["auth_required"] != true || m["server_password"] != s.Password {
		t.Fatalf("new file: %v", m)
	}
	// Running again changes nothing and keeps the password.
	s2, changed, _ := PrepareOBSWebSocket(p)
	if changed || s2.Password != s.Password {
		t.Fatalf("second run: %+v %v", s2, changed)
	}

	// OBS's own first-run file: server off, password set. Only the switch is flipped.
	p = filepath.Join(dir, "b.json")
	_ = os.WriteFile(p, []byte(`{"alerts_enabled":true,"auth_required":true,"first_load":false,"server_enabled":false,"server_password":"Abc123","server_port":4466,"something_new":[1,2]}`), 0o644)
	s, changed, err = PrepareOBSWebSocket(p)
	if err != nil || !changed || !s.Enabled || s.Password != "Abc123" || s.Port != 4466 {
		t.Fatalf("existing: %+v %v %v", s, changed, err)
	}
	m = readRaw(t, p)
	if m["alerts_enabled"] != true || m["something_new"] == nil || m["server_port"] != float64(4466) {
		t.Fatalf("other settings not kept: %v", m)
	}

	// Someone turned the password off in OBS: respected, no password used.
	p = filepath.Join(dir, "c.json")
	_ = os.WriteFile(p, []byte(`{"first_load":false,"server_enabled":true,"auth_required":false,"server_password":"old","server_port":4455}`), 0o644)
	s, changed, _ = PrepareOBSWebSocket(p)
	if changed || s.Password != "" || !s.Enabled {
		t.Fatalf("auth off: %+v %v", s, changed)
	}

	// Damaged file: replaced with working settings.
	p = filepath.Join(dir, "d.json")
	_ = os.WriteFile(p, []byte(`{not json`), 0o644)
	s, changed, err = PrepareOBSWebSocket(p)
	if err != nil || !changed || !s.Enabled || s.Password == "" {
		t.Fatalf("damaged: %+v %v %v", s, changed, err)
	}

	// Reading a missing file.
	if ReadOBSWebSocketSettings(filepath.Join(dir, "none.json")).Found {
		t.Fatal("missing file reported as found")
	}
}

// With automatic setup off, OBS's file is left alone and config.json's details are used.
func TestManualOBSConnection(t *testing.T) {
	tmp := t.TempDir()
	wsPath := filepath.Join(tmp, "ws.json")
	orig := `{"first_load":false,"server_enabled":false,"server_password":"x","server_port":4455}`
	_ = os.WriteFile(wsPath, []byte(orig), 0o644)

	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.SetupOBSWebSocket = false
	cfg.ManageOBS = false
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: 1, Password: "manual"}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)

	e := NewEngine(configPath, NewLogger(""))
	e.Platform = newFakePlatform()
	e.OBSWebSocketPath = wsPath
	e.processPoll = 50 * time.Millisecond
	e.Start()
	defer e.Shutdown()
	time.Sleep(300 * time.Millisecond)
	if got := e.obs.cfg; got != cfg.OBS {
		t.Fatalf("connection: %+v", got)
	}
	if data, _ := os.ReadFile(wsPath); string(data) != orig {
		t.Fatalf("OBS's file was changed: %s", data)
	}
}

// OBS opened by the user with the server off: warned in the status, file untouched.
func TestOBSOpenWithServerOff(t *testing.T) {
	tmp := t.TempDir()
	wsPath := filepath.Join(tmp, "ws.json")
	orig := `{"first_load":false,"server_enabled":false,"server_password":"x","server_port":1}`
	_ = os.WriteFile(wsPath, []byte(orig), 0o644)

	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)

	fp := newFakePlatform()
	fp.set(9000, "obs64.exe")
	e := NewEngine(configPath, NewLogger(""))
	e.Platform = fp
	e.OBSWebSocketPath = wsPath
	e.processPoll = 50 * time.Millisecond
	e.Start()
	defer e.Shutdown()
	waitFor(t, "warning", 2*time.Second, func() bool { return e.Snapshot().OBSWebSocketOff })
	if data, _ := os.ReadFile(wsPath); string(data) != orig {
		t.Fatal("changed OBS's settings while it was open")
	}

	// User closes OBS: the server gets turned on, ready for next time.
	fp.set(9000, "")
	waitFor(t, "server on", 2*time.Second, func() bool { return ReadOBSWebSocketSettings(wsPath).Enabled })
	waitFor(t, "warning cleared", time.Second, func() bool { return !e.Snapshot().OBSWebSocketOff })
}
