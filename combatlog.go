package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Parsing
// ---------------------------------------------------------------------------

type LogEvent struct {
	Type        string // "start", "end", "zone", "combatant", "me"
	InstanceID  string
	Bracket     string
	Rated       bool
	Team        int // combatant: that player's team (0 or 1)
	WinningTeam int
	DurationSec int
	ZoneName    string
	GUID        string
	SpecID      int
}

func splitCSV(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(out, cur.String())
}

func field(f []string, i int) string {
	if i < len(f) {
		return strings.TrimSpace(f[i])
	}
	return ""
}

// ParseLine turns one combat log line into an event we care about, or nil.
// Lines look like:  11/28/2026 16:45:00.1234-5  ARENA_MATCH_START,2547,33,3v3,1
func ParseLine(line string) *LogEvent {
	body := line
	if i := strings.Index(line, "  "); i >= 0 {
		body = line[i+2:]
	}
	body = strings.TrimSpace(body)
	switch {
	case strings.HasPrefix(body, "ARENA_MATCH_START,"):
		// ARENA_MATCH_START,instanceID,unk,matchType,flag
		// The last field is 1 for rated 3v3 but 0 for (always rated) Solo
		// Shuffle, so the bracket name decides what's rated.
		f := splitCSV(body)
		bracket := field(f, 3)
		rated := !strings.Contains(strings.ToLower(bracket), "skirmish")
		return &LogEvent{Type: "start", InstanceID: field(f, 1), Bracket: bracket, Rated: rated}
	case strings.HasPrefix(body, "ARENA_MATCH_END,"):
		// ARENA_MATCH_END,winningTeam,matchDuration,newRatingTeam1,newRatingTeam2
		f := splitCSV(body)
		d, _ := strconv.Atoi(field(f, 2))
		w, err := strconv.Atoi(field(f, 1))
		if err != nil {
			w = -1
		}
		return &LogEvent{Type: "end", DurationSec: d, WinningTeam: w}
	case strings.HasPrefix(body, "COMBATANT_INFO,"):
		// COMBATANT_INFO,playerGUID,team,<stats>,currentSpecID,[talents],...
		// The number of stats has changed between game versions, so the spec
		// is found as the value just before the talent list (the first "[").
		f := strings.SplitN(body, ",", 40)
		team, err := strconv.Atoi(field(f, 2))
		if err != nil {
			return nil
		}
		for i := 4; i < len(f); i++ {
			if strings.HasPrefix(f[i], "[") {
				spec, err := strconv.Atoi(field(f, i-1))
				if err != nil {
					return nil
				}
				return &LogEvent{Type: "combatant", GUID: field(f, 1), Team: team, SpecID: spec}
			}
		}
		return nil
	case strings.HasPrefix(body, "ZONE_CHANGE,"):
		f := splitCSV(body)
		return &LogEvent{Type: "zone", InstanceID: field(f, 1), ZoneName: field(f, 2)}
	}
	// Any other event: if its source is "me" (the player who wrote the log),
	// report that player's GUID so we know which team is ours.
	// EVENT,sourceGUID,"sourceName",sourceFlags,...
	if !strings.Contains(body, ",Player-") {
		return nil
	}
	f := strings.SplitN(body, ",", 5)
	if len(f) < 5 || !strings.HasPrefix(f[1], "Player-") {
		return nil
	}
	flags, err := strconv.ParseUint(strings.TrimPrefix(f[3], "0x"), 16, 32)
	if err != nil {
		return nil
	}
	const affiliationMine, typePlayer = 0x1, 0x400
	if flags&affiliationMine != 0 && flags&typePlayer != 0 {
		return &LogEvent{Type: "me", GUID: f[1]}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Finding the Logs folder
// ---------------------------------------------------------------------------

// extraLogFolderCandidates is filled in by the Windows build (from the registry).
var extraLogFolderCandidates = func() []string { return nil }

func FindLogsFolder(setting string) (string, error) {
	if setting != "" && setting != "auto" {
		if st, err := os.Stat(setting); err == nil && st.IsDir() {
			return setting, nil
		}
		return "", errors.New("the wowLogsFolder in Settings doesn't exist: " + setting)
	}
	candidates := extraLogFolderCandidates()
	patterns := []string{
		`Program Files (x86)\World of Warcraft\_retail_\Logs`,
		`Program Files\World of Warcraft\_retail_\Logs`,
		`World of Warcraft\_retail_\Logs`,
		`Games\World of Warcraft\_retail_\Logs`,
		`Battle.net\World of Warcraft\_retail_\Logs`,
		`Blizzard\World of Warcraft\_retail_\Logs`,
	}
	for _, d := range "CDEFGH" {
		for _, p := range patterns {
			candidates = append(candidates, string(d)+`:\`+p)
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c, nil
		}
	}
	var roots []string
	for _, d := range "CDEFGH" {
		roots = append(roots, string(d)+`:\`)
	}
	if found := searchForWowLogs(roots, 5, 4000); found != "" {
		return found, nil
	}
	return "", errors.New("couldn't find WoW's Logs folder; set wowLogsFolder in Settings")
}

var skipDirs = map[string]bool{
	"windows": true, "$recycle.bin": true, "system volume information": true, "programdata": true,
	"appdata": true, "recovery": true, "windowsapps": true, "node_modules": true, "steamapps": true,
	"config.msi": true, "msocache": true, "perflogs": true, "$windows.~bt": true, "$windows.~ws": true,
}

// searchForWowLogs walks folders breadth-first (to maxDepth, visiting at most
// maxDirs folders) looking for World of Warcraft\_retail_\Logs, so installs
// like D:\Games\Blizzard\World of Warcraft\World of Warcraft are found too.
func searchForWowLogs(roots []string, maxDepth, maxDirs int) string {
	type item struct {
		path  string
		depth int
	}
	var queue []item
	for _, r := range roots {
		if st, err := os.Stat(r); err == nil && st.IsDir() {
			queue = append(queue, item{r, 0})
		}
	}
	visited := 0
	for len(queue) > 0 && visited < maxDirs {
		it := queue[0]
		queue = queue[1:]
		visited++
		logs := filepath.Join(it.path, "_retail_", "Logs")
		if strings.EqualFold(filepath.Base(it.path), "World of Warcraft") {
			if st, err := os.Stat(logs); err == nil && st.IsDir() {
				return logs
			}
		}
		if it.depth >= maxDepth {
			continue
		}
		entries, err := os.ReadDir(it.path)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || skipDirs[strings.ToLower(e.Name())] || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			queue = append(queue, item{filepath.Join(it.path, e.Name()), it.depth + 1})
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Tailing the newest WoWCombatLog*.txt
// ---------------------------------------------------------------------------

var combatLogName = regexp.MustCompile(`(?i)^WoWCombatLog.*\.txt$`)

type CombatLogTail struct {
	folder  string
	poll    time.Duration
	onLine  func(string)
	onFile  func(string)
	file    string
	offset  int64
	partial string
	first   bool
	stop    chan struct{}
	once    sync.Once
}

func NewCombatLogTail(folder string, poll time.Duration, onLine func(string), onFile func(string)) *CombatLogTail {
	return &CombatLogTail{folder: folder, poll: poll, onLine: onLine, onFile: onFile, first: true, stop: make(chan struct{})}
}

func (t *CombatLogTail) Start() {
	go func() {
		ticker := time.NewTicker(t.poll)
		defer ticker.Stop()
		t.tick()
		for {
			select {
			case <-t.stop:
				return
			case <-ticker.C:
				t.tick()
			}
		}
	}()
}

func (t *CombatLogTail) Stop() { t.once.Do(func() { close(t.stop) }) }

func (t *CombatLogTail) newest() (string, int64) {
	entries, err := os.ReadDir(t.folder)
	if err != nil {
		return "", 0
	}
	var best string
	var bestTime time.Time
	var bestSize int64
	for _, e := range entries {
		if e.IsDir() || !combatLogName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime, bestSize = filepath.Join(t.folder, e.Name()), info.ModTime(), info.Size()
		}
	}
	return best, bestSize
}

func (t *CombatLogTail) tick() {
	name, size := t.newest()
	if name == "" {
		t.first = false
		return
	}
	if name != t.file {
		// Skip what's already in the file at startup; read new files from the start.
		if t.first {
			t.offset = size
		} else {
			t.offset = 0
		}
		t.file = name
		t.partial = ""
		if t.onFile != nil {
			t.onFile(name)
		}
	}
	t.first = false

	st, err := os.Stat(t.file)
	if err != nil {
		return
	}
	if st.Size() < t.offset {
		t.offset, t.partial = 0, ""
	}
	if st.Size() == t.offset {
		return
	}
	f, err := os.Open(t.file)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return
	}
	buf := make([]byte, st.Size()-t.offset)
	n, _ := io.ReadFull(f, buf)
	t.offset += int64(n)
	text := t.partial + string(buf[:n])
	lines := strings.Split(text, "\n")
	t.partial = lines[len(lines)-1]
	for _, l := range lines[:len(lines)-1] {
		l = strings.TrimRight(l, "\r")
		if l != "" {
			t.onLine(l)
		}
	}
}
