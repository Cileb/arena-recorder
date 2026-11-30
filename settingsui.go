package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

//go:embed settings.html
var settingsPage []byte

// SettingsUI serves the settings page to this PC only (127.0.0.1), protected
// by a random token that changes every time the app starts.
type SettingsUI struct {
	engine *Engine
	token  string
	ln     net.Listener
	srv    *http.Server

	// Optional, set by the Windows build.
	GetStartup func() bool
	SetStartup func(bool) error
	Updates    *UpdateManager
	OpenURL    func(string) // opens a page in the user's browser
	// tests only: accept a non-Discord webhook (a fake server).
	allowTestWebhook func(string) bool
}

func NewSettingsUI(e *Engine) (*SettingsUI, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ui := &SettingsUI{engine: e, token: hex.EncodeToString(b[:]), ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("/", ui.page)
	mux.HandleFunc("/api/settings", ui.settings)
	mux.HandleFunc("/api/check", ui.check)
	mux.HandleFunc("/api/status", ui.status)
	mux.HandleFunc("/api/checklist", ui.checklist)
	mux.HandleFunc("/api/obs/create-scene", ui.createScene)
	mux.HandleFunc("/api/cleanup/preview", ui.cleanupPreview)
	mux.HandleFunc("/api/update", ui.update)
	mux.HandleFunc("/api/sharing", ui.sharing)
	mux.HandleFunc("/api/youtube/connect", ui.youtubeConnect)
	mux.HandleFunc("/api/youtube/disconnect", ui.youtubeDisconnect)
	mux.HandleFunc("/api/upload", ui.uploadAction)
	mux.HandleFunc("/api/discord/test", ui.discordTest)
	mux.HandleFunc(oauthCallbackPath, ui.oauthCallback)
	ui.srv = &http.Server{Handler: ui.guard(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = ui.srv.Serve(ln) }()
	return ui, nil
}

func (ui *SettingsUI) URL() string {
	return fmt.Sprintf("http://%s/?t=%s", ui.ln.Addr().String(), ui.token)
}

func (ui *SettingsUI) Close() { _ = ui.srv.Close() }

// guard rejects anything that isn't from this app's own page: the Host must
// be our address (stops DNS-rebinding tricks), and API calls must carry the
// token, which other websites can't know.
func (ui *SettingsUI) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ui.ln.Addr().String() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		tok := r.Header.Get("X-Token")
		if r.URL.Path == "/" {
			tok = r.URL.Query().Get("t")
		}
		if r.URL.Path == oauthCallbackPath && r.Method == http.MethodGet {
			// Google's redirect after sign-in can't carry the token; the
			// one-time state value in it is checked instead.
			tok = ui.token
		}
		if subtle.ConstantTimeCompare([]byte(tok), []byte(ui.token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+ui.ln.Addr().String() {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (ui *SettingsUI) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; img-src 'self' data:")
	_, _ = w.Write(settingsPage)
}

type settingsPayload struct {
	Config           Config      `json:"config"`
	StartWithWindows *bool       `json:"startWithWindows"`
	Detected         detected    `json:"detected,omitempty"`
	BuiltinComps     [][2]string `json:"builtinComps,omitempty"`
	ConfigPath       string      `json:"configPath,omitempty"`
}

type detected struct {
	LogsFolder    string `json:"logsFolder"`
	LogsFolderErr string `json:"logsFolderError"`
	OBSPath       string `json:"obsPath"`
	OBSPathErr    string `json:"obsPathError"`
	CanManageOBS  bool   `json:"canManageOBS"`
}

func (ui *SettingsUI) detect() detected {
	var d detected
	if s := ui.engine.Snapshot(); s.LogsFolder != "" {
		d.LogsFolder = s.LogsFolder
	} else if f, err := FindLogsFolder("auto"); err == nil {
		d.LogsFolder = f
	} else {
		d.LogsFolderErr = err.Error()
	}
	if p := ui.engine.Platform; p != nil {
		d.CanManageOBS = true
		if path, err := p.FindOBS("auto"); err == nil {
			d.OBSPath = path
		} else {
			d.OBSPathErr = err.Error()
		}
	}
	return d
}

func (ui *SettingsUI) settings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		p := settingsPayload{
			Config:       ui.engine.Config(),
			Detected:     ui.detect(),
			BuiltinComps: defaultComps,
			ConfigPath:   ui.engine.configPath,
		}
		if ui.GetStartup != nil {
			v := ui.GetStartup()
			p.StartWithWindows = &v
		}
		writeJSON(w, p)
	case http.MethodPost:
		var p settingsPayload
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"ok": false, "errors": map[string]string{"": "couldn't read the settings: " + err.Error()}})
			return
		}
		cfg := normalizeConfig(p.Config)
		if errs := ValidateConfig(cfg, ui.engine.Platform); len(errs) > 0 {
			writeJSON(w, map[string]any{"ok": false, "errors": errs})
			return
		}
		if err := ui.engine.ApplyConfig(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "errors": map[string]string{"": "couldn't save: " + err.Error()}})
			return
		}
		if p.StartWithWindows != nil && ui.SetStartup != nil && ui.GetStartup != nil && ui.GetStartup() != *p.StartWithWindows {
			if err := ui.SetStartup(*p.StartWithWindows); err != nil {
				writeJSON(w, map[string]any{"ok": false, "errors": map[string]string{"startWithWindows": err.Error()}})
				return
			}
		}
		writeJSON(w, map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// check validates one field while the user types.
func (ui *SettingsUI) check(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&q); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ok, msg := true, ""
	switch q.Kind {
	case "logsFolder":
		v := strings.TrimSpace(q.Value)
		if v == "" || v == "auto" {
			break
		}
		if _, err := FindLogsFolder(cleanPath(v)); err != nil {
			ok, msg = false, "That folder doesn't exist."
		} else if !hasCombatLogs(cleanPath(v)) {
			msg = "Folder found, but there are no combat logs in it yet. Is this WoW's _retail_\\Logs folder?"
		} else {
			msg = "Found it."
		}
	case "obsPath":
		v := strings.TrimSpace(q.Value)
		if v == "" || v == "auto" || ui.engine.Platform == nil {
			break
		}
		if path, err := ui.engine.Platform.FindOBS(cleanPath(v)); err != nil {
			ok, msg = false, "Can't find obs64.exe there."
		} else {
			msg = "Found " + path
		}
	case "comp":
		if _, err := parseCompRule("x", q.Value); err != nil {
			ok, msg = false, err.Error()
		} else {
			msg = describeRule(q.Value)
		}
	}
	writeJSON(w, map[string]any{"ok": ok, "message": msg})
}

func (ui *SettingsUI) status(w http.ResponseWriter, r *http.Request) {
	s := ui.engine.Snapshot()
	obs := map[OBSState]string{
		OBSConnecting: "connecting", OBSConnected: "connected", OBSUnreachable: "unreachable",
		OBSNeedsPassword: "needs-password", OBSBadPassword: "bad-password",
	}[s.OBS]
	writeJSON(w, map[string]any{
		"obs":             obs,
		"wowRunning":      s.WowRunning,
		"recording":       s.Recording,
		"match":           s.Match.Label(),
		"logsFolder":      s.LogsFolder,
		"logsError":       s.LogsFolderErr,
		"obsLaunchErr":    s.OBSLaunchErr,
		"obsSetup":        ui.engine.Config().SetupOBSWebSocket,
		"obsWebSocketOff": s.OBSWebSocketOff,
		"combatLogOff":    s.CombatLogOff,
		"sceneMissing":    s.SceneMissing,
		"diskLow":         s.DiskLow,
		"paused":          s.Paused,
		"lastSaved":       s.LastSaved,
	})
}

func hasCombatLogs(folder string) bool {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if combatLogName.MatchString(e.Name()) {
			return true
		}
	}
	return false
}

// cleanPath accepts paths pasted with quotes around them.
func cleanPath(p string) string {
	return strings.Trim(strings.TrimSpace(p), `"'`)
}

// describeRule turns "rogue + mage + priest healer" into a readable check.
func describeRule(def string) string {
	r, err := parseCompRule("x", def)
	if err != nil {
		return ""
	}
	parts := make([]string, len(r.Slots))
	for i, s := range r.Slots {
		switch {
		case s.class == "" && s.healer == 1:
			parts[i] = "any healer"
		case s.class == "":
			parts[i] = "anyone"
		case s.spec != "":
			parts[i] = s.spec + " " + s.class
		case s.healer == 1:
			parts[i] = s.class + " healer"
		default:
			parts[i] = s.class
		}
	}
	return "Matches " + strings.Join(parts, " + ")
}

// normalizeConfig tidies values coming from the settings page.
func normalizeConfig(c Config) Config {
	c.WowLogsFolder = cleanPath(c.WowLogsFolder)
	if c.WowLogsFolder == "" {
		c.WowLogsFolder = "auto"
	}
	c.OBSPath = cleanPath(c.OBSPath)
	if c.OBSPath == "" {
		c.OBSPath = "auto"
	}
	c.OBS.Host = strings.TrimSpace(c.OBS.Host)
	if c.OBS.Host == "" {
		c.OBS.Host = "127.0.0.1"
	}
	if c.Brackets == nil {
		c.Brackets = []string{}
	}
	c.Sharing.ClientID = strings.TrimSpace(c.Sharing.ClientID)
	c.Sharing.ClientSecret = strings.TrimSpace(c.Sharing.ClientSecret)
	c.Sharing.DiscordWebhook = strings.TrimSpace(c.Sharing.DiscordWebhook)
	c.Sharing.Playlist = strings.TrimSpace(c.Sharing.Playlist)
	if c.Sharing.Brackets == nil {
		c.Sharing.Brackets = []string{}
	}
	if c.CompNames == nil {
		c.CompNames = map[string]string{}
	}
	clean := map[string]string{}
	for k, v := range c.CompNames {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" || v != "" {
			clean[k] = v
		}
	}
	c.CompNames = clean
	if c.PollIntervalMs == 0 {
		c.PollIntervalMs = 500
	}
	return c
}

// ValidateConfig returns problems keyed by setting, or nil if all is well.
func ValidateConfig(c Config, p Platform) map[string]string {
	errs := map[string]string{}
	if c.WowLogsFolder != "auto" {
		if st, err := os.Stat(c.WowLogsFolder); err != nil || !st.IsDir() {
			errs["wowLogsFolder"] = "That folder doesn't exist."
		}
	}
	if c.OBS.Port < 1 || c.OBS.Port > 65535 {
		errs["obs.port"] = "Port must be between 1 and 65535."
	}
	if c.OBSPath != "auto" && p != nil {
		if _, err := p.FindOBS(c.OBSPath); err != nil {
			errs["obsPath"] = "Can't find obs64.exe there."
		}
	}
	if c.StopDelaySeconds < 0 || c.StopDelaySeconds > 120 {
		errs["stopDelaySeconds"] = "Use 0 to 120 seconds."
	}
	if c.MaxMatchMinutes < 1 || c.MaxMatchMinutes > 180 {
		errs["maxMatchMinutes"] = "Use 1 to 180 minutes."
	}
	if c.Cleanup.MaxAgeDays < 0 || c.Cleanup.MaxAgeDays > 3650 {
		errs["cleanup.maxAgeDays"] = "Use 1 to 3650 days."
	}
	if c.Cleanup.MaxTotalGB < 0 || c.Cleanup.MaxTotalGB > 100000 {
		errs["cleanup.maxTotalGB"] = "Use a size between 1 and 100000 GB."
	}
	if c.Cleanup.Enabled && c.Cleanup.MaxAgeDays == 0 && c.Cleanup.MaxTotalGB == 0 {
		errs["cleanup.maxAgeDays"] = "Choose an age or a size limit (or both)."
	}
	if c.LowDiskWarningGB < 0 || c.LowDiskWarningGB > 10000 {
		errs["lowDiskWarningGB"] = "Use 0 to 10000 GB."
	}
	sh := c.Sharing
	switch sh.Privacy {
	case "unlisted", "private", "public":
	default:
		errs["sharing.privacy"] = "Choose unlisted, private or public."
	}
	if sh.ClientID != "" && !strings.HasSuffix(strings.TrimSpace(sh.ClientID), ".apps.googleusercontent.com") {
		errs["sharing.clientId"] = "That doesn't look like a client ID. It ends in .apps.googleusercontent.com."
	}
	if sh.DiscordWebhook != "" && !discordWebhookURL.MatchString(strings.TrimSpace(sh.DiscordWebhook)) {
		errs["sharing.discordWebhook"] = "That isn't a Discord webhook link. It starts with https://discord.com/api/webhooks/."
	}
	if sh.MaxUploadMbps < 0 || sh.MaxUploadMbps > 10000 {
		errs["sharing.maxUploadMbps"] = "Use 0 (no limit) up to 10000."
	}
	if len([]rune(sh.TitleFormat)) > 200 {
		errs["sharing.titleFormat"] = "Keep it under 200 characters."
	}
	if len([]rune(sh.Playlist)) > 150 {
		errs["sharing.playlist"] = "Keep it under 150 characters."
	}
	if !c.RecordRated && !c.RecordUnrated {
		errs["recordRated"] = "With both off, nothing would be recorded."
	}
	names := make([]string, 0, len(c.CompNames))
	for k := range c.CompNames {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		def := c.CompNames[name]
		key := "compNames." + name
		if name == "" {
			errs[key] = "Give this comp a name."
			continue
		}
		if strings.TrimSpace(def) == "" {
			errs[key] = "Say who's in it, e.g. Rogue + Mage + Druid healer."
			continue
		}
		if _, err := parseCompRule(name, def); err != nil {
			errs[key] = err.Error()
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

// ApplyConfig saves new settings and puts them into effect straight away.
func (e *Engine) ApplyConfig(cfg Config) error {
	done := make(chan error, 1)
	e.post(func() {
		if err := SaveConfig(e.configPath, cfg); err != nil {
			done <- err
			return
		}
		e.loadConfig(false)
		done <- nil
	})
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		return fmt.Errorf("timed out")
	}
}

// ---------------------------------------------------------------------------
// Setup check
// ---------------------------------------------------------------------------

type checkItem struct {
	ID     string `json:"id"`
	State  string `json:"state"` // ok, warn, bad, wait
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Action string `json:"action,omitempty"` // "create-scene"
}

func (ui *SettingsUI) checklist(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"items": ui.buildChecklist()})
}

func (ui *SettingsUI) buildChecklist() []checkItem {
	e := ui.engine
	s := e.Snapshot()
	cfg := e.Config()
	var items []checkItem

	// 1. OBS installed
	if p := e.Platform; p != nil {
		if path, err := p.FindOBS(cfg.OBSPath); err == nil {
			items = append(items, checkItem{ID: "obs", State: "ok", Title: "OBS is installed", Detail: path})
		} else {
			items = append(items, checkItem{ID: "obs", State: "bad", Title: "Can't find OBS",
				Detail: "Install OBS Studio from obsproject.com, or set where it's installed under OBS below."})
		}
	}

	// 2. Connection
	startsWithWoW := cfg.ManageOBS && cfg.StartOBSWithWoW
	conn := checkItem{ID: "connection", Title: "Connected to OBS"}
	switch {
	case s.OBS == OBSConnected:
		conn.State, conn.Detail = "ok", "Arena Recorder can start and stop recordings."
	case s.OBSWebSocketOff:
		conn.State, conn.Title, conn.Detail = "bad", "OBS needs a restart", "OBS is open with its WebSocket server off. Close OBS, and it will be turned on before OBS next starts."
	case s.OBS == OBSNeedsPassword || s.OBS == OBSBadPassword:
		conn.State, conn.Title = "bad", "OBS didn't accept the password"
		if cfg.SetupOBSWebSocket {
			conn.Detail = "Close OBS and open it again."
		} else {
			conn.Detail = "Check the WebSocket password under OBS below."
		}
	case startsWithWoW && !s.WowRunning:
		conn.State, conn.Title, conn.Detail = "wait", "OBS starts with WoW", "Arena Recorder will connect when it starts OBS."
	default:
		conn.State, conn.Title, conn.Detail = "warn", "Not connected to OBS", "Waiting for OBS to open."
	}
	items = append(items, conn)

	// 3. Scene
	scene := checkItem{ID: "scene", Title: "OBS records WoW"}
	if s.OBS != OBSConnected {
		scene.State, scene.Detail = "wait", "Checked once Arena Recorder is connected to OBS."
	} else {
		c := e.CheckOBSScene()
		e.refreshSceneStatus(c)
		switch c.State {
		case "wow":
			scene.State, scene.Detail = "ok", fmt.Sprintf("The scene %q captures the WoW window.", c.Scene)
		case "fullscreen":
			scene.State, scene.Detail = "ok", fmt.Sprintf("The scene %q captures any full-screen game. That works while WoW is full screen; if your recordings come out black, capture the WoW window instead.", c.Scene)
			scene.Action = "create-scene"
		case "screen":
			scene.State, scene.Detail = "ok", fmt.Sprintf("The scene %q captures your whole display, which includes WoW when it's on that screen.", c.Scene)
		case "missing":
			scene.State, scene.Title = "bad", "OBS's scene doesn't show WoW"
			scene.Detail = fmt.Sprintf("Nothing in the scene %q captures WoW, so recordings would be blank. Arena Recorder can add a scene that captures the WoW window and switch OBS to it.", c.Scene)
			scene.Action = "create-scene"
		default:
			scene.State, scene.Detail = "wait", "Couldn't check OBS's scene right now."
		}
	}
	items = append(items, scene)

	// 4. Logs folder
	logs := s.LogsFolder
	if logs == "" {
		logs, _ = FindLogsFolder(cfg.WowLogsFolder)
	}
	if logs != "" {
		items = append(items, checkItem{ID: "logs", State: "ok", Title: "Found WoW's Logs folder", Detail: logs})
	} else {
		items = append(items, checkItem{ID: "logs", State: "bad", Title: "Can't find WoW's Logs folder",
			Detail: "Set it under World of Warcraft below."})
	}

	// 5. Combat logging this session
	cl := checkItem{ID: "combatlog", Title: "WoW is writing a combat log"}
	switch {
	case !s.WowRunning:
		cl.State, cl.Title, cl.Detail = "wait", "Combat logging", "Checked while WoW is running. Type /combatlog in WoW each time you start it, unless an addon does it for you."
	case s.CombatLogOff:
		cl.State, cl.Title, cl.Detail = "bad", "WoW isn't writing a combat log", "Type /combatlog in WoW. Without it, matches can't be detected or recorded."
	default:
		newest, ok := newestCombatLog(s.LogsFolder)
		if ok && !s.WowSince.IsZero() && !newest.Before(s.WowSince.Add(-2*time.Second)) {
			cl.State, cl.Detail = "ok", "Matches will be detected."
		} else {
			cl.State, cl.Title, cl.Detail = "warn", "No combat log yet", "Type /combatlog in WoW once you're in game, unless an addon does it for you."
		}
	}
	items = append(items, cl)

	// 6. Disk space
	dir := s.RecordDir
	if dir == "" {
		items = append(items, checkItem{ID: "disk", State: "wait", Title: "Space for recordings", Detail: "Checked once Arena Recorder is connected to OBS."})
	} else if free, ok := diskFree(dir); ok {
		it := checkItem{ID: "disk", State: "ok", Title: "Space for recordings", Detail: fmt.Sprintf("%s free in %s", formatGB(free), dir)}
		if cfg.LowDiskWarningGB > 0 && float64(free)/1e9 < cfg.LowDiskWarningGB {
			it.State, it.Title = "warn", "Running low on space"
			if !cfg.Cleanup.Enabled {
				it.Detail += ". Turning on cleanup under Recording below would help."
			}
		}
		items = append(items, it)
	}
	return items
}

func (ui *SettingsUI) createScene(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	c, err := ui.engine.CreateWoWScene()
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "scene": c})
}

// ---------------------------------------------------------------------------
// Cleanup preview: what the cleanup settings on screen would do right now.
// ---------------------------------------------------------------------------

func (ui *SettingsUI) cleanupPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var c CleanupConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var entries []RecordingEntry
	if ui.engine.ledger != nil {
		entries = ui.engine.ledger.Entries()
	}
	p := PlanCleanup(entries, c, time.Now())
	writeJSON(w, map[string]any{
		"count": p.Count, "total": formatGB(p.TotalBytes),
		"deleteCount": len(p.Delete), "free": formatGB(p.FreeBytes),
		"lastCleanup": ui.engine.Snapshot().LastCleanup,
	})
}

// ---------------------------------------------------------------------------
// Updates
// ---------------------------------------------------------------------------

func (ui *SettingsUI) update(w http.ResponseWriter, r *http.Request) {
	m := ui.Updates
	if m == nil {
		writeJSON(w, UpdateState{Current: version})
		return
	}
	if r.Method == http.MethodPost {
		var q struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&q); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch q.Action {
		case "check":
			m.Check(true)
		case "install":
			go func() { _ = m.Install() }()
			time.Sleep(200 * time.Millisecond) // so the reply shows "installing"
		}
	}
	writeJSON(w, m.State())
}
