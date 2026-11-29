package main

import (
	"errors"
	"os"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Combat logging: is WoW writing a combat log this session?
// ---------------------------------------------------------------------------

// WoW only writes a combat log after /combatlog (or an addon) turns it on, and
// that has to happen again every time WoW starts. Without it nothing gets
// recorded, so warn when WoW has been running a while with no log being written.

// newestCombatLog returns the last time any combat log in folder was written.
func newestCombatLog(folder string) (time.Time, bool) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return time.Time{}, false
	}
	var newest time.Time
	found := false
	for _, en := range entries {
		if !combatLogName.MatchString(en.Name()) {
			continue
		}
		info, err := en.Info()
		if err != nil {
			continue
		}
		if !found || info.ModTime().After(newest) {
			newest, found = info.ModTime(), true
		}
	}
	return newest, found
}

// checkCombatLogging runs on the event loop while WoW is running.
func (e *Engine) checkCombatLogging(now time.Time) {
	m := &e.obsm
	if !m.wowRunning || m.wowSince.IsZero() {
		e.setCombatLogOff(false)
		return
	}
	if now.Sub(m.wowSince) < e.combatLogGrace || now.Sub(m.lastLogCheck) < e.combatLogCheckEvery {
		return
	}
	m.lastLogCheck = now
	folder := e.Snapshot().LogsFolder
	if folder == "" {
		return // the logs folder problem is reported on its own
	}
	newest, ok := newestCombatLog(folder)
	// A little slack for file systems that store times coarsely.
	off := !ok || newest.Before(m.wowSince.Add(-2*time.Second))
	e.setCombatLogOff(off)
}

func (e *Engine) setCombatLogOff(off bool) {
	if e.Snapshot().CombatLogOff == off {
		return
	}
	e.update(func(s *Status) { s.CombatLogOff = off })
	if off {
		e.log.Printf("WoW is running but isn't writing a combat log. Type /combatlog in WoW.")
		if !e.obsm.combatLogWarned {
			e.obsm.combatLogWarned = true
			e.notify("Arena Recorder", "WoW isn't writing a combat log, so matches won't be recorded. Type /combatlog in WoW (you need to do this each time WoW starts, unless an addon does it).", true)
		}
	} else {
		e.log.Printf("WoW is writing a combat log.")
	}
}

// ---------------------------------------------------------------------------
// OBS scene: does what OBS records actually show WoW?
// ---------------------------------------------------------------------------

type SceneCheck struct {
	// "wow": a source captures the WoW window.
	// "fullscreen": a game capture set to "any fullscreen application".
	// "screen": a display capture, which includes WoW when it's on that screen.
	// "missing": nothing in the scene shows WoW.
	// "unknown": not connected to OBS, or OBS didn't answer.
	State  string `json:"state"`
	Scene  string `json:"scene"`
	Source string `json:"source,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (s SceneCheck) OK() bool {
	return s.State == "wow" || s.State == "fullscreen" || s.State == "screen"
}

type sceneItem struct {
	SourceName string  `json:"sourceName"`
	SourceType string  `json:"sourceType"`
	InputKind  *string `json:"inputKind"`
	Enabled    bool    `json:"sceneItemEnabled"`
	IsGroup    *bool   `json:"isGroup"`
}

// windowExe pulls the exe out of OBS's "title:class:exe" window setting.
func windowExe(window string) string {
	parts := strings.Split(window, ":")
	if len(parts) < 3 {
		return ""
	}
	exe := strings.ReplaceAll(parts[2], "#3A", ":")
	return strings.ReplaceAll(exe, "#22", "#")
}

func isWoWWindow(window string) bool { return isWoWProcess(windowExe(window)) }

// CheckOBSScene looks through OBS's current scene, including nested scenes
// and groups, for a source that shows WoW. Safe to call from any goroutine.
func (e *Engine) CheckOBSScene() SceneCheck {
	if e.obs == nil || e.obs.State() != OBSConnected {
		return SceneCheck{State: "unknown"}
	}
	var cur struct {
		Name    string `json:"currentProgramSceneName"`
		NameNew string `json:"sceneName"`
	}
	if err := e.obs.Request("GetCurrentProgramScene", nil, &cur); err != nil {
		return SceneCheck{State: "unknown", Error: err.Error()}
	}
	scene := cur.Name
	if scene == "" {
		scene = cur.NameNew
	}
	best := SceneCheck{State: "missing", Scene: scene}
	rank := map[string]int{"missing": 0, "screen": 1, "fullscreen": 2, "wow": 3}
	seen := map[string]bool{}
	var walk func(name string, group bool, depth int) error
	walk = func(name string, group bool, depth int) error {
		if depth > 4 || seen[name] {
			return nil
		}
		seen[name] = true
		req := "GetSceneItemList"
		if group {
			req = "GetGroupSceneItemList"
		}
		var list struct {
			Items []sceneItem `json:"sceneItems"`
		}
		if err := e.obs.Request(req, map[string]any{"sceneName": name}, &list); err != nil {
			return err
		}
		for _, it := range list.Items {
			if !it.Enabled {
				continue
			}
			if it.IsGroup != nil && *it.IsGroup {
				if err := walk(it.SourceName, true, depth+1); err != nil {
					return err
				}
				continue
			}
			if it.SourceType == "OBS_SOURCE_TYPE_SCENE" {
				if err := walk(it.SourceName, false, depth+1); err != nil {
					return err
				}
				continue
			}
			if it.InputKind == nil {
				continue
			}
			state := ""
			switch kind := *it.InputKind; {
			case kind == "game_capture":
				var s struct {
					Settings struct {
						Mode   string `json:"capture_mode"`
						Window string `json:"window"`
					} `json:"inputSettings"`
				}
				if e.obs.Request("GetInputSettings", map[string]any{"inputName": it.SourceName}, &s) != nil {
					continue
				}
				switch s.Settings.Mode {
				case "window":
					if isWoWWindow(s.Settings.Window) {
						state = "wow"
					}
				case "hotkey":
				default: // "any_fullscreen" is the default, so it may be left out
					state = "fullscreen"
				}
			case kind == "window_capture":
				var s struct {
					Settings struct {
						Window string `json:"window"`
					} `json:"inputSettings"`
				}
				if e.obs.Request("GetInputSettings", map[string]any{"inputName": it.SourceName}, &s) == nil && isWoWWindow(s.Settings.Window) {
					state = "wow"
				}
			case kind == "monitor_capture":
				state = "screen"
			}
			if state != "" && rank[state] > rank[best.State] {
				best.State, best.Source = state, it.SourceName
			}
		}
		return nil
	}
	if err := walk(scene, false, 0); err != nil {
		return SceneCheck{State: "unknown", Scene: scene, Error: err.Error()}
	}
	return best
}

const (
	wowSceneName  = "Arena Recorder"
	wowSourceName = "WoW Game Capture"
)

// CreateWoWScene adds a scene with a Game Capture of the WoW window and
// switches OBS to it. Existing scenes and sources are reused, never replaced.
func (e *Engine) CreateWoWScene() (SceneCheck, error) {
	if e.obs == nil || e.obs.State() != OBSConnected {
		return SceneCheck{State: "unknown"}, errors.New("Arena Recorder isn't connected to OBS right now. Start WoW (or OBS) and try again.")
	}
	exe := e.Snapshot().WowExe
	if exe == "" {
		exe = "Wow.exe"
	}
	var scenes struct {
		Scenes []struct {
			Name string `json:"sceneName"`
		} `json:"scenes"`
	}
	if err := e.obs.Request("GetSceneList", nil, &scenes); err != nil {
		return SceneCheck{}, err
	}
	exists := false
	for _, s := range scenes.Scenes {
		if s.Name == wowSceneName {
			exists = true
		}
	}
	if !exists {
		if err := e.obs.Request("CreateScene", map[string]any{"sceneName": wowSceneName}, nil); err != nil {
			return SceneCheck{}, err
		}
	}
	err := e.obs.Request("CreateInput", map[string]any{
		"sceneName": wowSceneName,
		"inputName": wowSourceName,
		"inputKind": "game_capture",
		"inputSettings": map[string]any{
			"capture_mode": "window",
			// title:class:exe. OBS finds the window by its exe by default,
			// so the title and class only need to be close.
			"window": "World of Warcraft:waApplication Window:" + exe,
		},
		"sceneItemEnabled": true,
	}, nil)
	if err != nil {
		// The source already exists (made earlier): put it in the scene instead.
		var list struct {
			Items []sceneItem `json:"sceneItems"`
		}
		inScene := false
		if e.obs.Request("GetSceneItemList", map[string]any{"sceneName": wowSceneName}, &list) == nil {
			for _, it := range list.Items {
				if it.SourceName == wowSourceName {
					inScene = true
				}
			}
		}
		if !inScene {
			if err2 := e.obs.Request("CreateSceneItem", map[string]any{"sceneName": wowSceneName, "sourceName": wowSourceName}, nil); err2 != nil {
				return SceneCheck{}, err
			}
		}
	}
	if err := e.obs.Request("SetCurrentProgramScene", map[string]any{"sceneName": wowSceneName}, nil); err != nil {
		return SceneCheck{}, err
	}
	e.log.Printf("Created the OBS scene %q with a Game Capture of %s, and switched to it.", wowSceneName, exe)
	check := e.CheckOBSScene()
	e.post(func() {
		e.sceneWarned = false
		e.update(func(s *Status) { s.SceneMissing = !check.OK() && check.State != "unknown" })
	})
	return check, nil
}

// checkSceneOnConnect warns once per OBS connection if the scene won't show WoW.
func (e *Engine) checkSceneOnConnect() {
	go func() {
		time.Sleep(1500 * time.Millisecond) // let OBS finish loading its scenes
		c := e.CheckOBSScene()
		if c.State == "unknown" {
			return
		}
		missing := !c.OK()
		e.post(func() {
			e.update(func(s *Status) { s.SceneMissing = missing })
			if missing {
				e.log.Printf("OBS's current scene (%s) doesn't seem to show WoW.", c.Scene)
				if !e.sceneWarned {
					e.sceneWarned = true
					e.notify("Arena Recorder", "OBS's current scene doesn't show WoW, so recordings would be blank. Right-click the tray icon > Settings to fix it.", true)
				}
			}
		})
	}()
}

// helper for settings: re-check the scene and update the status.
func (e *Engine) refreshSceneStatus(c SceneCheck) {
	if c.State == "unknown" {
		return
	}
	missing := !c.OK()
	e.post(func() {
		if e.Snapshot().SceneMissing != missing {
			e.update(func(s *Status) { s.SceneMissing = missing })
		}
	})
}
