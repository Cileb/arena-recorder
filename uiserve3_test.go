package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestServeUI3 serves the settings page with YouTube connected and
// recordings in every upload state. UI3_URL_FILE=path.
func TestServeUI3(t *testing.T) {
	out := os.Getenv("UI3_URL_FILE")
	if out == "" {
		t.Skip("set UI3_URL_FILE")
	}
	rig := newUploadRig(t, func(c *SharingConfig) { c.Brackets = []string{"2v2", "3v3"} })
	e := rig.e
	day := 24 * time.Hour
	now := time.Now()
	a := rig.addRecording(t, "a.mkv", 1200, RecordingEntry{Bracket: "3v3", Rated: true, Matchup: "RMP vs Cupid", Result: "loss", SavedAt: now.Add(-3 * day)})
	b := rig.addRecording(t, "b.mkv", 900, RecordingEntry{Bracket: "2v2", Rated: true, Matchup: "RM vs WL", Result: "win", SavedAt: now.Add(-2 * day)})
	c := rig.addRecording(t, "c.mkv", 800, RecordingEntry{Bracket: "Rated Solo Shuffle", Rated: true, SavedAt: now.Add(-day)})
	_ = rig.addRecording(t, "d.mkv", 700, RecordingEntry{Bracket: "Skirmish", SavedAt: now.Add(-20 * time.Hour)})
	_ = e.uploads.Enqueue(a.Path, false)
	_ = e.uploads.Enqueue(b.Path, false)
	waitFor(t, "two up", 5*time.Second, func() bool { return rig.entry(b.Path).Upload != nil && rig.entry(b.Path).Upload.State == "done" })
	_ = os.Remove(c.Path)
	_ = e.uploads.Enqueue(c.Path, true)
	waitFor(t, "failed", 5*time.Second, func() bool { return rig.entry(c.Path).Upload != nil && rig.entry(c.Path).Upload.State == "failed" })
	_ = os.WriteFile(c.Path, []byte("x"), 0o644)
	e.update(func(s *Status) { s.Recording = true })
	q := rig.addRecording(t, "q.mkv", 600, RecordingEntry{Bracket: "3v3", Rated: true, Matchup: "TSG vs Jungle", Result: "win", SavedAt: now.Add(-time.Hour)})
	_ = e.uploads.Enqueue(q.Path, false)

	ui, err := NewSettingsUI(e)
	if err != nil {
		t.Fatal(err)
	}
	ui.OpenURL = func(string) {}
	_ = os.WriteFile(out, []byte(ui.URL()), 0o644)
	_ = filepath.Join
	time.Sleep(100 * time.Second)
}
