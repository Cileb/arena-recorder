package main

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Platform is what the engine needs from the OS to manage OBS.
// The Windows build provides the real one; tests use a fake.
type Platform interface {
	// ProcessNames lists running processes as (pid, exe file name) pairs.
	ProcessNames() (map[int]string, error)
	// FindOBS returns the path to obs64.exe.
	FindOBS(setting string) (string, error)
	// LaunchOBS starts OBS minimized to the tray and returns its process ID.
	LaunchOBS(path string) (int, error)
	// CloseProcess asks a process to close, and ends it if it doesn't within the timeout.
	CloseProcess(pid int, timeout time.Duration) error
}

var wowExe = regexp.MustCompile(`(?i)^wow[a-z0-9_-]*\.exe$`)

func isWoWProcess(name string) bool {
	return wowExe.MatchString(name) && !strings.Contains(strings.ToLower(name), "voiceproxy")
}

func isOBSProcess(name string) bool {
	n := strings.ToLower(name)
	return n == "obs64.exe" || n == "obs32.exe" || n == "obs.exe"
}

// findOBSIn checks the given paths for an OBS executable.
func findOBSIn(setting string, candidates []string, exists func(string) bool) (string, error) {
	if setting != "" && setting != "auto" {
		p := setting
		if !strings.HasSuffix(strings.ToLower(p), ".exe") {
			p = filepath.Join(p, "bin", "64bit", "obs64.exe")
		}
		if exists(p) {
			return p, nil
		}
		return "", errors.New("obsPath in Settings doesn't point to obs64.exe: " + setting)
	}
	for _, c := range candidates {
		if exists(c) {
			return c, nil
		}
	}
	return "", errors.New("couldn't find OBS; set obsPath in Settings to the folder OBS is installed in")
}

// ---------------------------------------------------------------------------
// Engine side: runs inside the engine's event loop
// ---------------------------------------------------------------------------

type obsManager struct {
	wowRunning bool
	checked    bool
	ownedPID   int  // OBS process we started, 0 if none
	closing    bool // a close of our OBS is in progress
	warnedFind bool

	wowSince        time.Time // when WoW was first seen running
	lastLogCheck    time.Time
	combatLogWarned bool
}

func (e *Engine) checkProcesses() {
	if e.Platform == nil {
		return
	}
	procs, err := e.Platform.ProcessNames()
	if err != nil {
		return
	}
	wow, obsPIDs, wowExe := false, map[int]bool{}, ""
	for pid, name := range procs {
		if isWoWProcess(name) {
			wow, wowExe = true, name
		}
		if isOBSProcess(name) {
			obsPIDs[pid] = true
		}
	}
	m := &e.obsm
	if e.AdoptOBSPID != 0 {
		// Restarted after an update: the OBS the old version started is ours.
		if obsPIDs[e.AdoptOBSPID] {
			m.ownedPID = e.AdoptOBSPID
			e.update(func(s *Status) { s.OBSStartedByUs = true })
		}
		e.AdoptOBSPID = 0
	}
	if m.ownedPID != 0 && !obsPIDs[m.ownedPID] && !m.closing {
		e.log.Printf("OBS was closed.")
		m.ownedPID = 0
	}

	first := !m.checked
	m.checked = true
	changed := wow != m.wowRunning
	m.wowRunning = wow
	if changed || first {
		e.update(func(s *Status) { s.WowRunning = wow; s.WowExe = wowExe })
		if wow {
			m.wowSince = time.Now()
			since := m.wowSince
			e.update(func(s *Status) { s.WowSince = since })
		} else {
			m.wowSince = time.Time{}
			m.combatLogWarned = false
		}
	}
	e.checkCombatLogging(time.Now())

	if changed && wow {
		e.log.Printf("WoW started.")
	}
	if changed && !wow {
		e.log.Printf("WoW closed.")
		if e.recording {
			e.log.Printf("Stopping the recording because WoW closed.")
			e.stopRecording(true)
		}
		if e.cfg.ManageOBS && e.cfg.CloseOBSWithWoW {
			e.closeOwnedOBS()
		}
	}
	if len(obsPIDs) == 0 {
		e.prepareOBSWebSocket()
	} else {
		e.checkOBSWebSocketWhileOpen()
	}
	if e.cfg.ManageOBS && (first || (changed && wow)) {
		if !e.cfg.StartOBSWithWoW || wow {
			e.ensureOBS(len(obsPIDs) > 0)
		}
	}
}

// ensureOBS starts OBS unless it is already running.
func (e *Engine) ensureOBS(running bool) {
	if running || e.obsm.ownedPID != 0 {
		return
	}
	path, err := e.Platform.FindOBS(e.cfg.OBSPath)
	if err != nil {
		e.update(func(s *Status) { s.OBSLaunchErr = err.Error() })
		if !e.obsm.warnedFind {
			e.log.Printf("%v", err)
			e.notify("Arena Recorder", "Couldn't find OBS to start it. Right-click the tray icon > Settings to set obsPath.", true)
			e.obsm.warnedFind = true
		}
		return
	}
	e.prepareOBSWebSocket()
	pid, err := e.Platform.LaunchOBS(path)
	if err != nil {
		e.log.Printf("Couldn't start OBS: %v", err)
		e.update(func(s *Status) { s.OBSLaunchErr = "couldn't start OBS: " + err.Error() })
		e.notify("Arena Recorder", "Couldn't start OBS: "+err.Error(), true)
		return
	}
	e.obsm.ownedPID = pid
	e.obsm.warnedFind = false
	e.log.Printf("Started OBS in the background (%s).", path)
	e.update(func(s *Status) { s.OBSLaunchErr = ""; s.OBSStartedByUs = true })
	if e.obs != nil {
		// Give OBS a few seconds to open its WebSocket server, then connect.
		time.AfterFunc(3*time.Second, e.obs.Wake)
	}
}

// closeOwnedOBS closes OBS, but only if this app started it and it isn't recording.
func (e *Engine) closeOwnedOBS() {
	m := &e.obsm
	if m.ownedPID == 0 || m.closing {
		return
	}
	if e.obs != nil && e.obs.State() == OBSConnected {
		var st struct {
			OutputActive bool `json:"outputActive"`
		}
		if e.obs.Request("GetRecordStatus", nil, &st) == nil && st.OutputActive {
			e.log.Printf("Leaving OBS open because it's recording something you started.")
			return
		}
	}
	pid := m.ownedPID
	m.closing = true
	e.log.Printf("Closing OBS.")
	go func() {
		err := e.Platform.CloseProcess(pid, 10*time.Second)
		e.post(func() {
			if err != nil {
				e.log.Printf("Couldn't close OBS: %v", err)
			}
			m.closing = false
			if m.ownedPID == pid {
				m.ownedPID = 0
			}
			e.update(func(s *Status) { s.OBSStartedByUs = false })
		})
	}()
}

// applyOBSManagement reacts to the OBS management settings being changed.
func (e *Engine) applyOBSManagement(old Config) {
	if e.Platform == nil || !e.obsm.checked {
		return
	}
	turnedOn := e.cfg.ManageOBS && !old.ManageOBS
	modeChanged := e.cfg.ManageOBS && old.StartOBSWithWoW && !e.cfg.StartOBSWithWoW
	if turnedOn || modeChanged {
		if !e.cfg.StartOBSWithWoW || e.obsm.wowRunning {
			procs, err := e.Platform.ProcessNames()
			if err == nil {
				running := false
				for _, n := range procs {
					if isOBSProcess(n) {
						running = true
					}
				}
				e.ensureOBS(running)
			}
		}
	}
}

// SetManageOBS turns automatic OBS start/stop on or off and saves it.
func (e *Engine) SetManageOBS(on bool) {
	e.post(func() {
		old := e.cfg
		e.cfg.ManageOBS = on
		e.saveConfigQuietly()
		e.update(func(s *Status) { s.ManageOBS = on })
		e.applyOBSManagement(old)
	})
}

// SetCloseOBSWithWoW saves whether OBS should close when WoW does.
func (e *Engine) SetCloseOBSWithWoW(on bool) {
	e.post(func() {
		e.cfg.CloseOBSWithWoW = on
		e.saveConfigQuietly()
		e.update(func(s *Status) { s.CloseOBSWithWoW = on })
	})
}

// DetachOBS hands over the OBS this app started (for a restart after an
// update), so quitting leaves it open. It returns its process ID, or 0.
func (e *Engine) DetachOBS() int {
	done := make(chan int, 1)
	e.post(func() {
		pid := e.obsm.ownedPID
		e.obsm.ownedPID = 0
		done <- pid
	})
	return <-done
}

// ReattachOBS undoes DetachOBS when the restart didn't happen.
func (e *Engine) ReattachOBS(pid int) {
	e.post(func() {
		if e.obsm.ownedPID == 0 {
			e.obsm.ownedPID = pid
		}
	})
}
