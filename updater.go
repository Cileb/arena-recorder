package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Set at build time:
//
//	-ldflags "-X main.version=1.2.0 -X main.updateRepo=owner/repo"
var (
	version    = "dev"
	updateRepo = ""
)

const (
	releaseExeName = "ArenaRecorder.exe"
	releaseShaName = "ArenaRecorder.exe.sha256"
	maxUpdateSize  = 200 << 20
)

// parseVersion reads "1.2.3" or "v1.2.3" (anything after a "-" or "+" is ignored).
func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+ "); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 3 || parts[0] == "" {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// isNewer reports whether candidate is a later version than current.
// A "dev" build is never offered updates.
func isNewer(candidate, current string) bool {
	c, ok1 := parseVersion(candidate)
	cur, ok2 := parseVersion(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if c[i] != cur[i] {
			return c[i] > cur[i]
		}
	}
	return false
}

type Release struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
	PageURL string `json:"url"`
	exeURL  string
	shaURL  string
}

type Updater struct {
	Repo    string // "owner/name"
	APIBase string // default https://api.github.com
	Client  *http.Client
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (u *Updater) get(ctx context.Context, url string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ArenaRecorder/"+version)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	return resp, nil
}

// Latest asks GitHub for the newest published release.
func (u *Updater) Latest(ctx context.Context) (Release, error) {
	base := u.APIBase
	if base == "" {
		base = "https://api.github.com"
	}
	resp, err := u.get(ctx, base+"/repos/"+u.Repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	var gh struct {
		Tag    string `json:"tag_name"`
		Body   string `json:"body"`
		URL    string `json:"html_url"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&gh); err != nil {
		return Release{}, fmt.Errorf("couldn't read the release info: %v", err)
	}
	r := Release{Version: strings.TrimPrefix(gh.Tag, "v"), Notes: gh.Body, PageURL: gh.URL}
	for _, a := range gh.Assets {
		switch a.Name {
		case releaseExeName:
			r.exeURL = a.URL
		case releaseShaName:
			r.shaURL = a.URL
		}
	}
	if _, ok := parseVersion(r.Version); !ok {
		return Release{}, fmt.Errorf("the latest release has an unexpected version %q", gh.Tag)
	}
	return r, nil
}

// Download fetches the release's exe into dir, checks it against the
// published SHA-256, and returns its path.
func (u *Updater) Download(ctx context.Context, r Release, dir string) (string, error) {
	if r.exeURL == "" || r.shaURL == "" {
		return "", fmt.Errorf("release %s is missing %s or %s", r.Version, releaseExeName, releaseShaName)
	}
	resp, err := u.get(ctx, r.shaURL, "")
	if err != nil {
		return "", err
	}
	shaText, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(shaText))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", errors.New("the published checksum is unreadable")
	}
	want := strings.ToLower(fields[0])

	resp, err = u.get(ctx, r.exeURL, "application/octet-stream")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	dest := filepath.Join(dir, releaseExeName+".new")
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", fmt.Errorf("can't write next to Arena Recorder (%v). Move it to a folder you can write to, like Documents", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxUpdateSize+1))
	cerr := f.Close()
	fail := func(e error) (string, error) { _ = os.Remove(dest); return "", e }
	if err != nil {
		return fail(fmt.Errorf("download failed: %v", err))
	}
	if cerr != nil {
		return fail(cerr)
	}
	if n > maxUpdateSize {
		return fail(errors.New("the download is far bigger than expected"))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fail(errors.New("the download doesn't match its published checksum, so it wasn't installed"))
	}
	head := make([]byte, 2)
	if g, err := os.Open(dest); err == nil {
		_, _ = io.ReadFull(g, head)
		g.Close()
	}
	if !bytes.Equal(head, []byte("MZ")) {
		return fail(errors.New("the download isn't a Windows program"))
	}
	return dest, nil
}

// SwapExe puts newFile in place of current. The running program can be
// renamed on Windows (but not deleted), so it becomes current+".old" and is
// removed by the next start. RestoreExe undoes it.
func SwapExe(current, newFile string) error {
	old := current + ".old"
	_ = os.Remove(old)
	if err := os.Rename(current, old); err != nil {
		return err
	}
	if err := os.Rename(newFile, current); err != nil {
		_ = os.Rename(old, current)
		return err
	}
	return nil
}

func RestoreExe(current string) error {
	old := current + ".old"
	if _, err := os.Stat(old); err != nil {
		return err
	}
	_ = os.Remove(current)
	return os.Rename(old, current)
}

// RemoveOldExe deletes what an update left behind. The old program may still
// be exiting, so it retries for a little while.
func RemoveOldExe(current string) {
	for i := 0; i < 20; i++ {
		err := os.Remove(current + ".old")
		if err == nil || os.IsNotExist(err) {
			_ = os.Remove(filepath.Join(filepath.Dir(current), releaseExeName+".new"))
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// UpdateManager: checking on a schedule, notifying, installing
// ---------------------------------------------------------------------------

type UpdateState struct {
	Current     string    `json:"current"`
	Enabled     bool      `json:"enabled"` // this build knows where to look
	Checking    bool      `json:"checking"`
	Installing  bool      `json:"installing"`
	Available   *Release  `json:"available"`
	Error       string    `json:"error"`
	LastChecked time.Time `json:"lastChecked"`
}

type UpdateManager struct {
	u       *Updater
	engine  *Engine
	log     *Logger
	exePath string

	// Restart starts the new exe and quits this one. Set by the platform code.
	Restart  func(exePath string) error
	OnChange func()

	mu       sync.Mutex
	st       UpdateState
	notified string
}

func NewUpdateManager(e *Engine, log *Logger, exePath string) *UpdateManager {
	m := &UpdateManager{engine: e, log: log, exePath: exePath}
	m.st.Current = version
	if updateRepo != "" {
		m.u = &Updater{Repo: updateRepo}
		m.st.Enabled = true
	}
	return m
}

func (m *UpdateManager) State() UpdateState {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st
	if st.Available != nil {
		r := *st.Available
		st.Available = &r
	}
	return st
}

func (m *UpdateManager) set(fn func(*UpdateState)) {
	m.mu.Lock()
	fn(&m.st)
	m.mu.Unlock()
	if m.OnChange != nil {
		m.OnChange()
	}
}

// Check looks for a newer release. When manual is false it only runs if
// automatic checks are on, and a new version is announced once.
func (m *UpdateManager) Check(manual bool) {
	if m.u == nil {
		return
	}
	if !manual && !m.engine.Config().CheckForUpdates {
		return
	}
	m.mu.Lock()
	if m.st.Checking || m.st.Installing {
		m.mu.Unlock()
		return
	}
	m.st.Checking = true
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := m.u.Latest(ctx)
	m.set(func(s *UpdateState) {
		s.Checking = false
		s.LastChecked = time.Now()
		if err != nil {
			s.Error = "Couldn't check for updates: " + err.Error()
			return
		}
		s.Error = ""
		if isNewer(r.Version, version) {
			s.Available = &r
		} else {
			s.Available = nil
		}
	})
	if err != nil {
		m.log.Printf("Update check failed: %v", err)
		return
	}
	if isNewer(r.Version, version) {
		m.log.Printf("Version %s is available (this is %s).", r.Version, version)
		m.mu.Lock()
		first := m.notified != r.Version
		m.notified = r.Version
		m.mu.Unlock()
		if first && !manual {
			m.engine.notify("Update available", fmt.Sprintf("Arena Recorder %s is ready. Right-click the tray icon > Update to install it.", r.Version), true)
		}
	}
}

// Install downloads the available version, checks it, swaps it in and restarts.
func (m *UpdateManager) Install() error {
	st := m.State()
	if st.Available == nil || m.u == nil {
		return errors.New("there's no update to install")
	}
	if st.Installing {
		return errors.New("already installing")
	}
	if m.engine.Snapshot().Recording {
		return errors.New("a match is being recorded. The update can be installed after it ends")
	}
	m.set(func(s *UpdateState) { s.Installing = true; s.Error = "" })
	err := m.install(*st.Available)
	if err != nil {
		m.log.Printf("Update failed: %v", err)
		m.set(func(s *UpdateState) { s.Installing = false; s.Error = "Update failed: " + err.Error() })
	}
	return err
}

func (m *UpdateManager) install(r Release) error {
	m.mu.Lock()
	rel := m.st.Available
	m.mu.Unlock()
	if rel != nil {
		r = *rel
	}
	m.log.Printf("Downloading version %s...", r.Version)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	newFile, err := m.u.Download(ctx, r, filepath.Dir(m.exePath))
	if err != nil {
		return err
	}
	if m.engine.Snapshot().Recording {
		_ = os.Remove(newFile)
		return errors.New("a match started while downloading. The update can be installed after it ends")
	}
	if err := SwapExe(m.exePath, newFile); err != nil {
		_ = os.Remove(newFile)
		return fmt.Errorf("couldn't replace the program file: %v", err)
	}
	m.log.Printf("Installed version %s. Restarting.", r.Version)
	if m.Restart == nil {
		return nil
	}
	if err := m.Restart(m.exePath); err != nil {
		_ = RestoreExe(m.exePath)
		return fmt.Errorf("couldn't start the new version, so the old one was put back: %v", err)
	}
	return nil
}

// Run checks shortly after startup and then once a day.
func (m *UpdateManager) Run(quit <-chan struct{}) {
	if m.u == nil {
		return
	}
	select {
	case <-time.After(time.Minute):
	case <-quit:
		return
	}
	m.Check(false)
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-quit:
			return
		case <-t.C:
			m.Check(false)
		}
	}
}
