package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Match struct {
	InstanceID  string
	Bracket     string
	Rated       bool
	StartedAt   time.Time
	WinningTeam int  // from the match end line
	Ended       bool // a match end line was seen
	Matchup     string
	Result      string // "win", "loss" or ""
}

func (m Match) Label() string {
	if m.Rated {
		return m.Bracket + " (rated)"
	}
	return m.Bracket
}

func (m Match) IsShuffle() bool { return strings.Contains(strings.ToLower(m.Bracket), "shuffle") }

// Status is what the tray shows.
type Status struct {
	OBS           OBSState
	LogsFolder    string
	LogsFolderErr string
	CombatLog     string
	Paused        bool
	Recording     bool
	Match         Match
	RecordingFrom time.Time
	LastSaved     string
	ConfigErr     string
	// These mirror settings so the menu can read them without waiting.
	ShowNotifications bool
	ManageOBS         bool
	StartOBSWithWoW   bool
	CloseOBSWithWoW   bool

	WowRunning     bool
	OBSStartedByUs bool
	OBSLaunchErr   string
	// OBS is open but its WebSocket server is turned off in OBS's settings.
	OBSWebSocketOff bool
	// WoW has been running a while without writing a combat log.
	CombatLogOff bool
	// OBS's current scene doesn't show WoW.
	SceneMissing bool
	WowExe       string

	WowSince  time.Time
	RecordDir string

	LastCleanup string
	DiskFree    int64
	DiskLow     bool
}

type Engine struct {
	configPath string
	log        *Logger
	obs        *OBSClient

	// Set by the UI before Start.
	OnChange func()
	Notify   func(title, body string)
	Platform Platform // nil: don't manage OBS
	// An OBS started by the previous version, before an update restart.
	AdoptOBSPID int
	// Where OBS keeps its WebSocket settings ("" to never touch them).
	OBSWebSocketPath string

	processPoll time.Duration
	quit        chan struct{}

	events chan func()

	smu    sync.Mutex
	status Status

	// Only touched inside the event loop.
	cfg         Config
	cfgModTime  time.Time
	tail        *CombatLogTail
	match       *Match
	recording   bool
	stopGen     int
	maxGen      int
	lastDir     string
	recordDir   string // OBS's recordings folder, as of the last connect
	warnedLogs  bool
	warnedOBS   OBSState
	paused      bool
	renameNow   bool
	obsm        obsManager
	wsWarned    bool // told the user OBS's WebSocket server is off
	sceneWarned bool
	ledger      *Ledger
	YT          *YouTube
	uploads     *Uploader
	// Where YouTube is (tests point this at a fake).
	YouTubeEndpoints    YouTubeEndpoints
	cleanupMu           sync.Mutex
	diskWarnedAt        time.Time
	combatLogGrace      time.Duration
	combatLogCheckEvery time.Duration
	wsErr               string

	// Who's in the current arena, from the combat log.
	myGUID     string
	combatants map[string]combatant
	// set when a match ends: the next player info line or match start
	// belongs to a new match, so the list starts over
	combatantsDone bool
	namer          *CompNamer
}

type combatant struct {
	Team   int
	SpecID int
}

func NewEngine(configPath string, log *Logger) *Engine {
	e := &Engine{configPath: configPath, log: log, events: make(chan func(), 256), processPoll: 3 * time.Second, quit: make(chan struct{}), combatLogGrace: 5 * time.Minute, combatLogCheckEvery: 10 * time.Second,
		OBSWebSocketPath: DefaultOBSWebSocketConfigPath()}
	e.status.OBS = OBSConnecting
	return e
}

func (e *Engine) post(fn func()) {
	e.events <- fn
}

func (e *Engine) Snapshot() Status {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.status
}

func (e *Engine) update(fn func(*Status)) {
	e.smu.Lock()
	fn(&e.status)
	e.smu.Unlock()
	if e.OnChange != nil {
		e.OnChange()
	}
}

func (e *Engine) notify(title, body string, always bool) {
	if e.Notify == nil {
		return
	}
	if always || e.cfg.ShowNotifications {
		e.Notify(title, body)
	}
}

func (e *Engine) Config() Config {
	done := make(chan Config, 1)
	e.post(func() { done <- e.cfg })
	return <-done
}

// Start loads the config, connects to OBS and starts watching the combat log.
func (e *Engine) Start() {
	e.loadConfig(true)
	if e.configPath != "" && e.ledger == nil {
		e.ledger = OpenLedger(filepath.Join(filepath.Dir(e.configPath), "recordings.json"))
	}
	if e.configPath != "" && e.ledger != nil {
		ep := e.YouTubeEndpoints
		if ep.TokenURL == "" {
			ep = googleEndpoints
		}
		e.YT = NewYouTube(filepath.Join(filepath.Dir(e.configPath), "youtube.token"), ep)
		e.YT.SetClient(e.cfg.Sharing.ClientID, e.cfg.Sharing.ClientSecret)
		e.uploads = NewUploader(e, e.YT, e.ledger)
		go e.uploads.Run(e.quit)
	}
	e.obs = NewOBSClient(e.obsConnection(), e.log, func(s OBSState) {
		e.post(func() { e.onOBSState(s) })
	})
	go e.obs.Run()
	go e.loop()
	e.post(e.startTail)
	if e.Platform != nil {
		e.post(e.checkProcesses)
		go e.every(e.processPoll, e.checkProcesses)
	}

	e.post(e.runCleanup)
	go e.every(time.Hour, e.runCleanup)
	go e.every(2*time.Second, func() {
		if st, err := os.Stat(e.configPath); err == nil && !st.ModTime().Equal(e.cfgModTime) {
			e.loadConfig(false)
		}
		if e.tail == nil {
			e.startTail()
		}
		e.refreshOBSConnection()
	})
}

// every runs fn on the event loop at each interval until Shutdown.
func (e *Engine) every(d time.Duration, fn func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-e.quit:
			return
		case <-t.C:
			e.post(func() {
				select {
				case <-e.quit: // queued before Shutdown ran
				default:
					fn()
				}
			})
		}
	}
}

func (e *Engine) loop() {
	for fn := range e.events {
		fn()
	}
}

func (e *Engine) loadConfig(first bool) {
	cfg, err := LoadConfig(e.configPath)
	if st, serr := os.Stat(e.configPath); serr == nil {
		e.cfgModTime = st.ModTime()
	}
	old := e.cfg
	e.cfg = cfg
	errText := ""
	if err != nil {
		errText = err.Error()
		e.log.Printf("Settings problem: %v", err)
		e.notify("Arena Recorder settings", errText, true)
	}
	namer, warnings := NewCompNamer(cfg.CompNames)
	e.namer = namer
	for _, w := range warnings {
		e.log.Printf("Settings problem: %s (skipped)", w)
	}
	e.update(func(s *Status) {
		s.ConfigErr = errText
		s.ShowNotifications = cfg.ShowNotifications
		s.ManageOBS = cfg.ManageOBS
		s.StartOBSWithWoW = cfg.StartOBSWithWoW
		s.CloseOBSWithWoW = cfg.CloseOBSWithWoW
	})
	if first {
		return
	}
	e.log.Printf("Settings reloaded.")
	if e.YT != nil {
		e.YT.SetClient(cfg.Sharing.ClientID, cfg.Sharing.ClientSecret)
		e.uploads.Wake()
	}
	if old.Cleanup != cfg.Cleanup {
		e.runCleanup()
	}
	if e.obs != nil {
		e.obs.Reconfigure(e.obsConnection())
	}
	if old.OBSPath != cfg.OBSPath {
		e.obsm.warnedFind = false
	}
	e.applyOBSManagement(old)
	if old.WowLogsFolder != cfg.WowLogsFolder || old.PollIntervalMs != cfg.PollIntervalMs {
		if e.tail != nil {
			e.tail.Stop()
			e.tail = nil
		}
		e.warnedLogs = false
		e.startTail()
	}
}

func (e *Engine) startTail() {
	folder, err := FindLogsFolder(e.cfg.WowLogsFolder)
	if err != nil {
		if !e.warnedLogs {
			e.log.Printf("%v", err)
			e.notify("Arena Recorder", "Can't find WoW's Logs folder. Right-click the tray icon > Settings to set it.", true)
			e.warnedLogs = true
		}
		e.update(func(s *Status) { s.LogsFolder = ""; s.LogsFolderErr = err.Error() })
		return
	}
	e.log.Printf("Watching WoW logs in %s", folder)
	e.update(func(s *Status) { s.LogsFolder = folder; s.LogsFolderErr = "" })
	lastMe := "" // only touched by the tail's goroutine
	e.tail = NewCombatLogTail(folder, time.Duration(e.cfg.PollIntervalMs)*time.Millisecond,
		func(line string) {
			ev := ParseLine(line)
			if ev == nil {
				return
			}
			if ev.Type == "me" {
				if ev.GUID == lastMe {
					return // already known; this fires on almost every line
				}
				lastMe = ev.GUID
			}
			e.post(func() { e.handle(ev) })
		},
		func(file string) {
			lastMe = ""
			e.log.Printf("Reading combat log %s", filepath.Base(file))
			e.post(func() { e.myGUID = "" })
			e.update(func(s *Status) { s.CombatLog = file })
		})
	e.tail.Start()
}

func (e *Engine) onOBSState(s OBSState) {
	prev := e.Snapshot().OBS
	e.update(func(st *Status) { st.OBS = s })
	if s == OBSConnected && prev != OBSConnected {
		e.sceneWarned = false
		e.checkSceneOnConnect()
		go func() {
			var r struct {
				Dir string `json:"recordDirectory"`
			}
			if e.obs.Request("GetRecordDirectory", nil, &r) == nil && r.Dir != "" {
				e.post(func() {
					e.recordDir = r.Dir
					e.update(func(s *Status) { s.RecordDir = r.Dir })
					e.importOldRecordings(r.Dir)
					e.checkDiskSpace(r.Dir)
				})
			}
		}()
	}
	if s == e.warnedOBS {
		return
	}
	auto := e.cfg.SetupOBSWebSocket && ReadOBSWebSocketSettings(e.OBSWebSocketPath).Found
	switch {
	case auto && (s == OBSNeedsPassword || s == OBSBadPassword):
		e.notify("Arena Recorder", "OBS didn't accept the password in its own settings. Close OBS and open it again.", true)
	case s == OBSNeedsPassword:
		e.notify("Arena Recorder", "OBS needs its WebSocket password. Right-click the tray icon > Settings to add it.", true)
	case s == OBSBadPassword:
		e.notify("Arena Recorder", "OBS rejected the WebSocket password. Right-click the tray icon > Settings to fix it.", true)
	}
	if s == OBSNeedsPassword || s == OBSBadPassword || s == OBSConnected {
		e.warnedOBS = s
	}
	// If OBS went away mid-match, our recording is gone too.
	if s != OBSConnected && e.recording {
		e.recording = false
		e.match = nil
		e.update(func(st *Status) { st.Recording = false })
	}
}

// SetPaused turns automatic recording on or off. A recording in progress keeps going.
func (e *Engine) SetPaused(p bool) {
	e.post(func() {
		e.paused = p
		if p {
			e.log.Printf("Auto-recording paused.")
		} else {
			e.log.Printf("Auto-recording resumed.")
		}
		e.update(func(s *Status) { s.Paused = p })
	})
}

// SetShowNotifications saves the notifications setting.
func (e *Engine) SetShowNotifications(on bool) {
	e.post(func() {
		e.cfg.ShowNotifications = on
		e.saveConfigQuietly()
		e.update(func(s *Status) { s.ShowNotifications = on })
	})
}

// saveConfigQuietly writes the current settings without triggering a reload.
func (e *Engine) saveConfigQuietly() {
	if err := SaveConfig(e.configPath, e.cfg); err != nil {
		e.log.Printf("Couldn't save settings: %v", err)
		return
	}
	if st, err := os.Stat(e.configPath); err == nil {
		e.cfgModTime = st.ModTime()
	}
}

// RecordingFolder asks OBS where recordings go, falling back to the last one saved.
func (e *Engine) RecordingFolder() string {
	done := make(chan string, 1)
	e.post(func() {
		var r struct {
			RecordDirectory string `json:"recordDirectory"`
		}
		if e.obs.Request("GetRecordDirectory", nil, &r) == nil && r.RecordDirectory != "" {
			e.lastDir = r.RecordDirectory
		}
		done <- e.lastDir
	})
	return <-done
}

// Shutdown stops any recording this app started and closes the OBS it started
// (if set to close OBS with WoW). It waits at most about 25 seconds.
func (e *Engine) Shutdown() {
	done := make(chan struct{})
	e.post(func() {
		close(e.quit)
		if e.tail != nil {
			e.tail.Stop()
			e.tail = nil
		}
		if e.recording {
			e.log.Printf("Quitting: stopping the current recording first.")
			e.renameNow = true
			e.stopRecording(true)
		}
		if pid := e.obsm.ownedPID; pid != 0 && e.Platform != nil && e.cfg.ManageOBS && e.cfg.CloseOBSWithWoW {
			userRecording := false
			if e.obs.State() == OBSConnected {
				var st struct {
					OutputActive bool `json:"outputActive"`
				}
				userRecording = e.obs.Request("GetRecordStatus", nil, &st) == nil && st.OutputActive
			}
			if !userRecording {
				e.log.Printf("Quitting: closing the OBS that Arena Recorder started.")
				if err := e.Platform.CloseProcess(pid, 10*time.Second); err != nil {
					e.log.Printf("Couldn't close OBS: %v", err)
				}
				e.obsm.ownedPID = 0
			}
		}
		close(done)
	})
	select {
	case <-done:
	case <-time.After(25 * time.Second):
	}
	e.obs.Stop()
}

// ---------------------------------------------------------------------------
// Match events
// ---------------------------------------------------------------------------

func (e *Engine) wants(ev *LogEvent) bool {
	if ev.Rated && !e.cfg.RecordRated {
		return false
	}
	if !ev.Rated && !e.cfg.RecordUnrated {
		return false
	}
	if len(e.cfg.Brackets) > 0 {
		for _, b := range e.cfg.Brackets {
			if strings.EqualFold(strings.TrimSpace(b), ev.Bracket) {
				return true
			}
		}
		return false
	}
	return true
}

func (e *Engine) handle(ev *LogEvent) {
	switch ev.Type {
	case "start":
		e.onStart(ev)
	case "end":
		e.onEnd(ev)
	case "zone":
		e.onZone(ev)
	case "combatant":
		if e.combatants == nil || e.combatantsDone {
			e.combatants = map[string]combatant{}
			e.combatantsDone = false
		}
		e.combatants[ev.GUID] = combatant{Team: ev.Team, SpecID: ev.SpecID}
	case "me":
		e.myGUID = ev.GUID
	}
}

func (e *Engine) onStart(ev *LogEvent) {
	// Solo Shuffle can log a start for each round: keep one recording going.
	if e.recording && e.match != nil && e.match.InstanceID == ev.InstanceID {
		if e.stopGen%2 == 1 {
			e.stopGen++
			e.log.Printf("Next round started, still recording.")
		}
		return
	}
	// Player info lines come with the match start. Keep any that arrived
	// since the last match ended; drop ones left over from an earlier match.
	if e.combatants == nil || e.combatantsDone {
		e.combatants = map[string]combatant{}
		e.combatantsDone = false
	}
	m := Match{InstanceID: ev.InstanceID, Bracket: ev.Bracket, Rated: ev.Rated, StartedAt: time.Now(), WinningTeam: -1}
	if e.paused {
		e.log.Printf("Arena match started: %s. Not recording (paused).", m.Label())
		return
	}
	if !e.wants(ev) {
		e.log.Printf("Arena match started: %s. Skipping (not in your record settings).", m.Label())
		return
	}
	e.log.Printf("Arena match started: %s.", m.Label())
	if e.recording {
		// A different arena while still recording the last one: finish that first.
		e.stopRecording(true)
	}
	if e.obs.State() != OBSConnected {
		e.log.Printf("Not connected to OBS, so this match won't be recorded.")
		e.notify("Arena Recorder", "A match started but OBS isn't connected, so it isn't being recorded.", true)
		return
	}
	var st struct {
		OutputActive bool `json:"outputActive"`
	}
	if err := e.obs.Request("GetRecordStatus", nil, &st); err != nil {
		e.log.Printf("Couldn't check OBS recording status: %v", err)
		return
	}
	if st.OutputActive {
		e.log.Printf("OBS is already recording, so that recording is left alone.")
		return
	}
	if err := e.obs.Request("StartRecord", nil, nil); err != nil {
		e.log.Printf("Couldn't start recording: %v", err)
		e.notify("Arena Recorder", "Couldn't start recording: "+err.Error(), true)
		return
	}
	e.match = &m
	e.recording = true
	e.log.Printf("Recording started.")
	if dir := e.recordDir; dir != "" {
		e.checkDiskSpace(dir)
	} else {
		e.checkDiskSpace(e.lastDir)
	}
	e.notify("Recording", m.Label(), false)
	e.update(func(s *Status) { s.Recording = true; s.Match = m; s.RecordingFrom = time.Now() })

	e.maxGen++
	gen := e.maxGen
	time.AfterFunc(time.Duration(e.cfg.MaxMatchMinutes)*time.Minute, func() {
		e.post(func() {
			if e.recording && e.maxGen == gen {
				e.log.Printf("Match ran over %d minutes. Stopping recording as a safety net.", e.cfg.MaxMatchMinutes)
				e.stopRecording(true)
			}
		})
	})
}

// stopGen is odd while a delayed stop is pending, even otherwise.
func (e *Engine) scheduleStop(d time.Duration) {
	if e.stopGen%2 == 0 {
		e.stopGen++
	} else {
		e.stopGen += 2
	}
	gen := e.stopGen
	time.AfterFunc(d, func() {
		e.post(func() {
			if e.stopGen == gen && e.recording {
				e.stopRecording(true)
			}
		})
	})
}

func (e *Engine) onEnd(ev *LogEvent) {
	if !e.recording || e.match == nil {
		e.combatantsDone = true
		return
	}
	e.match.Ended = true
	e.match.WinningTeam = ev.WinningTeam
	e.match.Matchup, e.match.Result = e.describeMatch(*e.match)
	e.combatantsDone = true
	// WoW logs a whole Solo Shuffle (all rounds) as one match, so every
	// bracket stops the same way.
	secs := e.cfg.StopDelaySeconds
	after := ""
	if ev.DurationSec > 0 {
		after = fmt.Sprintf(" after %ds", ev.DurationSec)
	}
	e.log.Printf("Match ended%s. Stopping recording in %ds.", after, secs)
	e.scheduleStop(time.Duration(secs) * time.Second)
}

func (e *Engine) onZone(ev *LogEvent) {
	if !e.recording || e.match == nil || ev.InstanceID == e.match.InstanceID {
		return
	}
	where := ev.ZoneName
	if where == "" {
		where = "another zone"
	}
	e.log.Printf("Left the arena (now in %s). Stopping recording.", where)
	e.stopRecording(true)
}

func (e *Engine) stopRecording(rename bool) {
	if e.stopGen%2 == 1 {
		e.stopGen++ // cancel any delayed stop that is still pending
	}
	if !e.recording {
		return
	}
	m := *e.match
	if !m.Ended {
		// Stopped without a match end (left early, WoW closed): name it from what we have.
		m.Matchup, m.Result = e.describeMatch(m)
		e.combatantsDone = true
	}
	if m.Matchup != "" {
		res := ""
		if m.Result != "" {
			res = " (" + m.Result + ")"
		}
		e.log.Printf("Matchup: %s%s", m.Matchup, res)
	}
	e.recording = false
	e.match = nil
	e.maxGen++
	e.update(func(s *Status) { s.Recording = false })

	var r struct {
		OutputPath string `json:"outputPath"`
	}
	if err := e.obs.Request("StopRecord", nil, &r); err != nil {
		e.log.Printf("Couldn't stop the recording: %v", err)
		e.notify("Arena Recorder", "Couldn't stop the recording: "+err.Error(), true)
		return
	}
	if r.OutputPath == "" {
		e.log.Printf("Recording stopped.")
		return
	}
	e.lastDir = filepath.Dir(r.OutputPath)
	e.log.Printf("Recording stopped: %s", r.OutputPath)
	if !rename || !e.cfg.RenameRecordings {
		e.savedNotice(r.OutputPath, m)
		return
	}
	if e.renameNow {
		// Quitting: rename before the app exits.
		final := renameRecording(r.OutputPath, m, e.log)
		if e.ledger != nil {
			e.ledger.Add(RecordingEntry{Path: final, SavedAt: m.StartedAt, Bracket: m.Bracket, Rated: m.Rated, Matchup: m.Matchup, Result: m.Result})
		}
		return
	}
	go func() {
		final := renameRecording(r.OutputPath, m, e.log)
		e.post(func() { e.savedNotice(final, m) })
	}()
}

func (e *Engine) savedNotice(path string, m Match) {
	e.recordSaved(path, m)
	name := filepath.Base(path)
	e.update(func(s *Status) { s.LastSaved = name })
	e.notify("Saved", name, false)
}

// describeMatch works out "RMP vs Cupid" (your team first) and win/loss for
// 2v2 and 3v3 (rated or skirmish). Solo Shuffle teams change every round, so
// it gets neither.
func (e *Engine) describeMatch(m Match) (matchup, result string) {
	if m.IsShuffle() || len(e.combatants) == 0 || e.namer == nil {
		return "", ""
	}
	teams := map[int][]Spec{}
	for _, c := range e.combatants {
		sp, ok := specs[c.SpecID]
		if !ok {
			sp = Spec{ID: c.SpecID, Short: "?"}
		}
		teams[c.Team] = append(teams[c.Team], sp)
	}
	if len(teams) != 2 {
		return "", ""
	}
	// Which team is ours? The log marks the player who wrote it as "mine".
	// (The last field of the match start line is not the team, despite some
	// documentation saying so.) Without that, the teams can't be ordered and
	// there's no win/loss.
	mine := -1
	if c, ok := e.combatants[e.myGUID]; ok {
		mine = c.Team
	}
	var ids []int
	for id := range teams {
		ids = append(ids, id)
	}
	if ids[0] > ids[1] {
		ids[0], ids[1] = ids[1], ids[0]
	}
	if mine == ids[1] {
		ids[0], ids[1] = ids[1], ids[0]
	}
	matchup = e.namer.Name(teams[ids[0]]) + " vs " + e.namer.Name(teams[ids[1]])
	if mine >= 0 && m.Ended && (m.WinningTeam == ids[0] || m.WinningTeam == ids[1]) {
		if m.WinningTeam == mine {
			result = "win"
		} else {
			result = "loss"
		}
	}
	return matchup, result
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9]+`)
var badFileChars = regexp.MustCompile(`[<>:"/\\|?*]+`)

// RecordingName builds e.g. "2026-11-28_19-45-02_3v3_RMP vs Cupid_win.mkv".
func RecordingName(m Match, ext string) string {
	bracket := strings.Trim(unsafeChars.ReplaceAllString(m.Bracket, "-"), "-")
	if bracket == "" {
		bracket = "arena"
	}
	name := m.StartedAt.Format("2006-01-02_15-04-05") + "_" + bracket
	if m.Matchup != "" {
		name += "_" + strings.TrimSpace(badFileChars.ReplaceAllString(m.Matchup, "-"))
	}
	if m.Result != "" {
		name += "_" + m.Result
	}
	return name + ext
}

// renameRecording gives the file a descriptive name once OBS has let go of it.
func renameRecording(file string, m Match, log *Logger) string {
	ext := filepath.Ext(file)
	base := strings.TrimSuffix(RecordingName(m, ext), ext)
	target := filepath.Join(filepath.Dir(file), base+ext)
	for n := 2; n < 100; n++ {
		if _, err := os.Stat(target); err != nil {
			break
		}
		target = filepath.Join(filepath.Dir(file), fmt.Sprintf("%s_%d%s", base, n, ext))
	}
	for i := 0; i < 20; i++ {
		if err := os.Rename(file, target); err == nil {
			log.Printf("Saved as %s", filepath.Base(target))
			return target
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Printf("Couldn't rename %s; it keeps its OBS name.", filepath.Base(file))
	return file
}
