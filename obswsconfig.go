package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
)

// OBS keeps its WebSocket server settings in
// %APPDATA%\obs-studio\plugin_config\obs-websocket\config.json
// (keys: server_enabled, server_port, auth_required, server_password, first_load).
// OBS reads the file when it starts, so it is only changed while OBS is closed.

// DefaultOBSWebSocketConfigPath returns where OBS keeps its WebSocket settings.
func DefaultOBSWebSocketConfigPath() string {
	base, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "obs-studio", "plugin_config", "obs-websocket", "config.json")
}

// OBSWebSocketSettings is what Arena Recorder needs from OBS's file.
type OBSWebSocketSettings struct {
	Found    bool
	Enabled  bool
	Port     int
	Password string // empty when OBS doesn't ask for one
}

func (s OBSWebSocketSettings) Connection() OBSConfig {
	port := s.Port
	if port == 0 {
		port = 4455
	}
	return OBSConfig{Host: "127.0.0.1", Port: port, Password: s.Password}
}

func readOBSWebSocketFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("empty settings file")
	}
	return m, nil
}

func settingsFromMap(m map[string]any) OBSWebSocketSettings {
	s := OBSWebSocketSettings{Found: true, Port: 4455}
	if v, ok := m["server_enabled"].(bool); ok {
		s.Enabled = v
	}
	if v, ok := m["server_port"].(float64); ok && v >= 1 && v <= 65535 {
		s.Port = int(v)
	}
	auth := true // OBS's default
	if v, ok := m["auth_required"].(bool); ok {
		auth = v
	}
	if pw, ok := m["server_password"].(string); ok && auth {
		s.Password = pw
	}
	return s
}

// ReadOBSWebSocketSettings reads OBS's WebSocket settings. Found is false if
// the file doesn't exist or can't be read.
func ReadOBSWebSocketSettings(path string) OBSWebSocketSettings {
	if path == "" {
		return OBSWebSocketSettings{}
	}
	m, err := readOBSWebSocketFile(path)
	if err != nil {
		return OBSWebSocketSettings{}
	}
	return settingsFromMap(m)
}

// PrepareOBSWebSocket turns OBS's WebSocket server on and makes sure it has a
// password, keeping everything else in the file as it is. Call it only while
// OBS is closed. changed is true if the file was written.
func PrepareOBSWebSocket(path string) (s OBSWebSocketSettings, changed bool, err error) {
	if path == "" {
		return s, false, errors.New("don't know where OBS keeps its settings")
	}
	m, err := readOBSWebSocketFile(path)
	if err != nil {
		// Missing, or damaged (OBS would ignore it and use its defaults,
		// which leave the server off), so starting fresh loses nothing.
		m = map[string]any{"alerts_enabled": false, "server_port": float64(4455)}
		changed = true
	}
	if v, _ := m["server_enabled"].(bool); !v {
		m["server_enabled"] = true
		changed = true
	}
	if _, ok := m["server_port"].(float64); !ok {
		m["server_port"] = float64(4455)
		changed = true
	}
	auth, hasAuth := m["auth_required"].(bool)
	if !hasAuth {
		auth = true
		m["auth_required"] = true
		changed = true
	}
	if pw, _ := m["server_password"].(string); auth && pw == "" {
		pw, err := randomPassword(20)
		if err != nil {
			return s, false, err
		}
		m["server_password"] = pw
		changed = true
	}
	// Stop OBS from treating its next start as a first run and replacing the password.
	if v, ok := m["first_load"].(bool); !ok || v {
		m["first_load"] = false
		changed = true
	}
	if changed {
		if err := writeFileAtomic(path, m); err != nil {
			return s, false, err
		}
	}
	return settingsFromMap(m), changed, nil
}

func randomPassword(n int) (string, error) {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			return "", err
		}
		b[i] = chars[k.Int64()]
	}
	return string(b), nil
}

func writeFileAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".arenarecorder.tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// Engine side: runs inside the engine's event loop
// ---------------------------------------------------------------------------

// obsConnection is how to reach OBS: from OBS's own settings when Arena
// Recorder sets up the connection, otherwise from the obs section of config.json.
func (e *Engine) obsConnection() OBSConfig {
	if e.cfg.SetupOBSWebSocket {
		if s := ReadOBSWebSocketSettings(e.OBSWebSocketPath); s.Found {
			return s.Connection()
		}
	}
	return e.cfg.OBS
}

// refreshOBSConnection picks up changes to OBS's settings, such as a new password.
func (e *Engine) refreshOBSConnection() {
	if e.obs != nil {
		e.obs.Reconfigure(e.obsConnection())
	}
}

// prepareOBSWebSocket turns on OBS's WebSocket server. Only call it while OBS is closed.
func (e *Engine) prepareOBSWebSocket() {
	if !e.cfg.SetupOBSWebSocket || e.OBSWebSocketPath == "" {
		return
	}
	_, changed, err := PrepareOBSWebSocket(e.OBSWebSocketPath)
	if err != nil {
		if err.Error() != e.wsErr {
			e.log.Printf("Couldn't set up OBS's WebSocket server: %v", err)
			e.wsErr = err.Error()
		}
		return
	}
	e.wsErr = ""
	if changed {
		e.log.Printf("Turned on OBS's WebSocket server and gave it a password (in %s).", e.OBSWebSocketPath)
	}
	e.wsWarned = false
	if e.Snapshot().OBSWebSocketOff {
		e.update(func(s *Status) { s.OBSWebSocketOff = false })
	}
	e.refreshOBSConnection()
}

// checkOBSWebSocketWhileOpen warns if OBS is open with its WebSocket server off,
// which can only be fixed by restarting OBS.
func (e *Engine) checkOBSWebSocketWhileOpen() {
	off := false
	if e.cfg.SetupOBSWebSocket && e.obs != nil && e.obs.State() != OBSConnected {
		s := ReadOBSWebSocketSettings(e.OBSWebSocketPath)
		off = s.Found && !s.Enabled
	}
	if off && !e.wsWarned {
		e.wsWarned = true
		e.log.Printf("OBS is open, but its WebSocket server is off.")
		e.notify("Arena Recorder", "OBS is open, but Arena Recorder can't control it yet. Close OBS and it will be set up next time OBS starts.", true)
	}
	if e.Snapshot().OBSWebSocketOff != off {
		e.update(func(s *Status) { s.OBSWebSocketOff = off })
	}
}
