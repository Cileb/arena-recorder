package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Ledger: the recordings Arena Recorder saved. Cleanup only ever deletes
// files listed here, never anything else in the recordings folder.
// ---------------------------------------------------------------------------

type RecordingEntry struct {
	Path    string      `json:"path"`
	SavedAt time.Time   `json:"savedAt"`
	Bracket string      `json:"bracket"`
	Rated   bool        `json:"rated"`
	Matchup string      `json:"matchup,omitempty"`
	Result  string      `json:"result,omitempty"` // "win", "loss" or ""
	Size    int64       `json:"size"`
	Upload  *UploadInfo `json:"upload,omitempty"`
}

type ledgerFile struct {
	// Folders already searched for recordings made before the ledger existed.
	Imported   []string         `json:"importedFolders"`
	Recordings []RecordingEntry `json:"recordings"`
	// YouTube playlists made or found for uploads: title -> playlist ID.
	Playlists map[string]string `json:"playlists,omitempty"`
}

func (l *Ledger) Playlist(title string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Playlists[strings.ToLower(strings.TrimSpace(title))]
}

func (l *Ledger) SetPlaylist(title, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.data.Playlists == nil {
		l.data.Playlists = map[string]string{}
	}
	key := strings.ToLower(strings.TrimSpace(title))
	if id == "" {
		delete(l.data.Playlists, key)
	} else {
		l.data.Playlists[key] = id
	}
	_ = l.saveLocked()
}

type Ledger struct {
	path string
	mu   sync.Mutex
	data ledgerFile
}

func OpenLedger(path string) *Ledger {
	l := &Ledger{path: path}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &l.data)
	}
	return l
}

func (l *Ledger) saveLocked() error {
	if l.path == "" {
		return nil
	}
	return writeFileAtomic(l.path, l.data)
}

func (l *Ledger) Add(r RecordingEntry) {
	if r.Upload != nil {
		u := *r.Upload
		r.Upload = &u
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, old := range l.data.Recordings {
		if strings.EqualFold(old.Path, r.Path) {
			if r.Upload == nil {
				r.Upload = old.Upload
			}
			l.data.Recordings[i] = r
			_ = l.saveLocked()
			return
		}
	}
	l.data.Recordings = append(l.data.Recordings, r)
	_ = l.saveLocked()
}

// Update changes one recording's entry and saves the list.
func (l *Ledger) Update(path string, fn func(*RecordingEntry)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.data.Recordings {
		if strings.EqualFold(l.data.Recordings[i].Path, path) {
			fn(&l.data.Recordings[i])
			return l.saveLocked()
		}
	}
	return fmt.Errorf("no recording %s", filepath.Base(path))
}

// Entries returns a copy of the list, upload details included, so callers
// never share anything Update changes.
func (l *Ledger) Entries() []RecordingEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]RecordingEntry(nil), l.data.Recordings...)
	for i := range out {
		if out[i].Upload != nil {
			u := *out[i].Upload
			out[i].Upload = &u
		}
	}
	return out
}

func (l *Ledger) remove(paths map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.data.Recordings[:0]
	for _, r := range l.data.Recordings {
		if !paths[r.Path] {
			kept = append(kept, r)
		}
	}
	l.data.Recordings = kept
	_ = l.saveLocked()
}

// oldName matches names this app gives recordings, e.g.
// "2026-11-28_19-45-02_3v3_RMP vs Cupid_win.mkv" or "..._Rated-Solo-Shuffle.mp4".
var oldName = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2})_([A-Za-z0-9-]+)(?:_(.*?))?(?:_(win|loss))?(?:_\d+)?\.(mkv|mp4|mov|flv|ts|fmp4|hybrid_mp4)$`)
var bracketToken = regexp.MustCompile(`(?i)^(\dv\d|.*shuffle.*|.*skirmish.*|arena)$`)

// ImportFolder adds recordings this app saved before the ledger existed,
// recognised by their file names. Each folder is only searched once.
func (l *Ledger) ImportFolder(dir string) int {
	if dir == "" {
		return 0
	}
	l.mu.Lock()
	for _, d := range l.data.Imported {
		if strings.EqualFold(d, dir) {
			l.mu.Unlock()
			return 0
		}
	}
	known := map[string]bool{}
	for _, r := range l.data.Recordings {
		known[strings.ToLower(r.Path)] = true
	}
	l.mu.Unlock()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var found []RecordingEntry
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		m := oldName.FindStringSubmatch(en.Name())
		if m == nil || !bracketToken.MatchString(m[2]) {
			continue
		}
		path := filepath.Join(dir, en.Name())
		if known[strings.ToLower(path)] {
			continue
		}
		info, err := en.Info()
		if err != nil {
			continue
		}
		saved, err := time.ParseInLocation("2006-01-02_15-04-05", m[1], time.Local)
		if err != nil {
			saved = info.ModTime()
		}
		bracket := strings.ReplaceAll(m[2], "-", " ")
		found = append(found, RecordingEntry{
			Path: path, SavedAt: saved, Bracket: bracket,
			Rated:   !strings.Contains(strings.ToLower(bracket), "skirmish"),
			Matchup: m[3], Result: m[4], Size: info.Size(),
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data.Recordings = append(l.data.Recordings, found...)
	l.data.Imported = append(l.data.Imported, dir)
	_ = l.saveLocked()
	return len(found)
}

// ---------------------------------------------------------------------------
// Cleanup rules
// ---------------------------------------------------------------------------

type CleanupConfig struct {
	Enabled    bool    `json:"enabled"`
	MaxAgeDays int     `json:"maxAgeDays"` // 0: no age limit
	MaxTotalGB float64 `json:"maxTotalGB"` // 0: no size limit
	KeepWins   bool    `json:"keepWins"`
}

type CleanupPlan struct {
	Delete     []RecordingEntry `json:"delete"`
	Count      int              `json:"count"`      // recordings tracked (that still exist)
	TotalBytes int64            `json:"totalBytes"` // their size
	FreeBytes  int64            `json:"freeBytes"`  // what deleting would free
	Missing    []string         `json:"-"`          // already gone; dropped from the list
}

// minAge protects files that were only just saved.
const minAge = 10 * time.Minute

// PlanCleanup works out which recordings the rules would delete. It only
// looks at the files; it doesn't delete anything.
func PlanCleanup(entries []RecordingEntry, c CleanupConfig, now time.Time) CleanupPlan {
	var p CleanupPlan
	type live struct {
		RecordingEntry
		size int64
	}
	var files []live
	for _, r := range entries {
		info, err := os.Stat(r.Path)
		if err != nil || info.IsDir() {
			if os.IsNotExist(err) {
				p.Missing = append(p.Missing, r.Path)
			}
			continue
		}
		files = append(files, live{r, info.Size()})
		p.Count++
		p.TotalBytes += info.Size()
	}
	if !c.Enabled {
		return p
	}
	sort.Slice(files, func(i, j int) bool { return files[i].SavedAt.Before(files[j].SavedAt) })
	deletable := func(f live) bool {
		if now.Sub(f.SavedAt) < minAge {
			return false
		}
		if f.Upload != nil && f.Upload.State == "queued" {
			return false // still to be uploaded
		}
		return !(c.KeepWins && f.Result == "win")
	}
	chosen := map[string]bool{}
	total := p.TotalBytes
	if c.MaxAgeDays > 0 {
		cutoff := now.AddDate(0, 0, -c.MaxAgeDays)
		for _, f := range files {
			if f.SavedAt.Before(cutoff) && deletable(f) {
				chosen[f.Path] = true
				total -= f.size
			}
		}
	}
	if c.MaxTotalGB > 0 {
		limit := int64(c.MaxTotalGB * 1e9)
		for _, f := range files { // oldest first
			if total <= limit {
				break
			}
			if !chosen[f.Path] && deletable(f) {
				chosen[f.Path] = true
				total -= f.size
			}
		}
	}
	for _, f := range files {
		if chosen[f.Path] {
			e := f.RecordingEntry
			e.Size = f.size
			p.Delete = append(p.Delete, e)
			p.FreeBytes += f.size
		}
	}
	return p
}

func formatGB(b int64) string {
	if b < 1e9 {
		mb := float64(b) / 1e6
		if mb < 1 {
			return "under 1 MB"
		}
		return fmt.Sprintf("%.0f MB", mb)
	}
	gb := float64(b) / 1e9
	if gb < 10 {
		return fmt.Sprintf("%.1f GB", gb)
	}
	return fmt.Sprintf("%.0f GB", gb)
}

// ---------------------------------------------------------------------------
// Engine side
// ---------------------------------------------------------------------------

// runCleanup deletes what the rules say to. It runs off the event loop, one at a time.
// Call it on the event loop.
func (e *Engine) runCleanup() {
	if e.ledger == nil {
		return
	}
	cfg := e.cfg.Cleanup
	go func() {
		if !e.cleanupMu.TryLock() {
			return
		}
		defer e.cleanupMu.Unlock()
		plan := PlanCleanup(e.ledger.Entries(), cfg, time.Now())
		gone := map[string]bool{}
		for _, p := range plan.Missing {
			gone[p] = true
		}
		deleted, freed := 0, int64(0)
		for _, r := range plan.Delete {
			if err := os.Remove(r.Path); err != nil {
				if os.IsNotExist(err) {
					gone[r.Path] = true
				} else {
					e.log.Printf("Cleanup: couldn't delete %s: %v", filepath.Base(r.Path), err)
				}
				continue
			}
			gone[r.Path] = true
			deleted++
			freed += r.Size
			e.log.Printf("Cleanup: deleted %s (%s, saved %s)", filepath.Base(r.Path), formatGB(r.Size), r.SavedAt.Format("2006-01-02"))
		}
		if len(gone) > 0 {
			e.ledger.remove(gone)
		}
		if deleted > 0 {
			msg := fmt.Sprintf("Deleted %d old recording", deleted)
			if deleted != 1 {
				msg += "s"
			}
			msg += fmt.Sprintf(" (%s) on %s", formatGB(freed), time.Now().Format("Jan 2"))
			e.log.Printf("Cleanup: %s.", msg)
			e.update(func(s *Status) { s.LastCleanup = msg })
		}
	}()
}

// recordSaved adds a finished recording to the ledger and runs the cleanup.
func (e *Engine) recordSaved(path string, m Match) {
	if e.ledger == nil || path == "" {
		return
	}
	var size int64
	if info, err := os.Stat(path); err == nil {
		size = info.Size()
	}
	e.ledger.Add(RecordingEntry{Path: path, SavedAt: m.StartedAt, Bracket: m.Bracket, Rated: m.Rated,
		Matchup: m.Matchup, Result: m.Result, Size: size})
	if e.uploads != nil && e.cfg.Sharing.YouTube {
		up := e.uploads
		go func() { _ = up.Enqueue(path, false) }()
	}
	e.runCleanup()
}

// importOldRecordings adds recordings from before the ledger existed, once per folder.
func (e *Engine) importOldRecordings(dir string) {
	if e.ledger == nil || dir == "" {
		return
	}
	go func() {
		if n := e.ledger.ImportFolder(dir); n > 0 {
			e.log.Printf("Found %d earlier Arena Recorder recordings in %s.", n, dir)
			e.post(e.runCleanup)
		}
	}()
}

// checkDiskSpace warns when the recordings drive is nearly full.
func (e *Engine) checkDiskSpace(dir string) {
	if dir == "" || e.cfg.LowDiskWarningGB <= 0 {
		return
	}
	free, ok := diskFree(dir)
	if !ok {
		return
	}
	low := float64(free)/1e9 < e.cfg.LowDiskWarningGB
	e.update(func(s *Status) { s.DiskFree = free; s.DiskLow = low })
	if low {
		e.log.Printf("Only %s free where recordings are saved (%s).", formatGB(free), dir)
		if time.Since(e.diskWarnedAt) > 6*time.Hour {
			e.diskWarnedAt = time.Now()
			e.notify("Arena Recorder", fmt.Sprintf("Only %s of space left where recordings are saved. Turn on cleanup in Settings, or free up space.", formatGB(free)), true)
		}
	}
}
