package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

type SharingConfig struct {
	YouTube      bool   `json:"youtube"` // upload new recordings
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	Privacy      string `json:"privacy"`  // unlisted, private, public
	Playlist     string `json:"playlist"` // playlist title; "" for none
	// Which matches: rated brackets by name ([] = every rated bracket), and skirmishes.
	Brackets       []string `json:"brackets"`
	UploadSkirmish bool     `json:"uploadSkirmish"`
	TitleFormat    string   `json:"titleFormat"`
	// Only upload while WoW is closed (uploads always pause during matches).
	WaitForWoWClosed bool    `json:"waitForWoWClosed"`
	MaxUploadMbps    float64 `json:"maxUploadMbps"` // 0: no limit
	DiscordWebhook   string  `json:"discordWebhook"`
}

const defaultTitleFormat = "{bracket} · {matchup} · {result} · {date}"

func defaultSharing() SharingConfig {
	return SharingConfig{Privacy: "unlisted", Playlist: "Arena Recorder", TitleFormat: defaultTitleFormat}
}

var discordWebhookURL = regexp.MustCompile(`^https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/webhooks/\d+/[\w-]+$`)

// ---------------------------------------------------------------------------
// What gets uploaded, and what it's called
// ---------------------------------------------------------------------------

type UploadInfo struct {
	// queued, done, failed. Queued includes uploads in progress.
	State      string    `json:"state"`
	Session    string    `json:"session,omitempty"` // resumable upload URL
	VideoID    string    `json:"videoId,omitempty"`
	URL        string    `json:"url,omitempty"`
	Privacy    string    `json:"privacy,omitempty"` // what YouTube actually set
	Error      string    `json:"error,omitempty"`
	Attempts   int       `json:"attempts,omitempty"`
	NextTry    time.Time `json:"nextTry,omitempty"`
	Playlisted bool      `json:"playlisted,omitempty"`
	Posted     bool      `json:"posted,omitempty"`
	ExtraTries int       `json:"extraTries,omitempty"` // playlist/Discord attempts
	Title      string    `json:"title,omitempty"`
}

func (c SharingConfig) wants(r RecordingEntry) bool {
	if !r.Rated {
		return c.UploadSkirmish
	}
	if len(c.Brackets) == 0 {
		return true
	}
	for _, b := range c.Brackets {
		if strings.EqualFold(strings.TrimSpace(b), r.Bracket) {
			return true
		}
	}
	return false
}

var titleSeps = regexp.MustCompile(`(\s*[·|•–—-]\s*)(?:[·|•–—-]\s*)+`)

func videoTitle(format string, r RecordingEntry) string {
	if strings.TrimSpace(format) == "" {
		format = defaultTitleFormat
	}
	result := ""
	switch r.Result {
	case "win":
		result = "Win"
	case "loss":
		result = "Loss"
	}
	t := r.SavedAt
	repl := strings.NewReplacer(
		"{bracket}", r.Bracket, "{matchup}", r.Matchup, "{result}", result,
		"{date}", t.Format("Jan 2, 2006"), "{time}", t.Format("3:04 PM"),
	)
	s := repl.Replace(format)
	// Drop separators left dangling by empty fields ("3v3 ·  · Win").
	for i := 0; i < 3; i++ {
		s = titleSeps.ReplaceAllString(s, "$1")
	}
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, "·|•–—- ")
	s = strings.NewReplacer("<", "", ">", "").Replace(s)
	if s == "" {
		s = "Arena match " + t.Format("Jan 2, 2006 3:04 PM")
	}
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100])
	}
	return s
}

func videoDescription(r RecordingEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s, recorded %s.\n", r.Bracket, r.SavedAt.Format("Monday, Jan 2, 2006 at 3:04 PM"))
	if r.Matchup != "" {
		fmt.Fprintf(&b, "Matchup: %s\n", r.Matchup)
	}
	switch r.Result {
	case "win":
		b.WriteString("Result: Win\n")
	case "loss":
		b.WriteString("Result: Loss\n")
	}
	b.WriteString("\nRecorded and uploaded by Arena Recorder.")
	return b.String()
}

// ---------------------------------------------------------------------------
// The queue
// ---------------------------------------------------------------------------

type Uploader struct {
	e      *Engine
	yt     *YouTube
	ledger *Ledger
	http   *http.Client

	wake chan struct{}

	mu      sync.Mutex
	current string // path being uploaded
	sent    int64
	total   int64
	waiting string // why the queue isn't moving, if it isn't

	chunkSize    int64
	now          func() time.Time
	quickRetries []time.Duration // waits before retrying a refused playlist add
}

func NewUploader(e *Engine, yt *YouTube, l *Ledger) *Uploader {
	return &Uploader{e: e, yt: yt, ledger: l, http: &http.Client{Timeout: 30 * time.Second},
		wake: make(chan struct{}, 1), chunkSize: 16 << 20, now: time.Now,
		quickRetries: []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second}}
}

func (u *Uploader) Wake() {
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

// Enqueue adds a recording. force skips the "which matches" filter (an upload
// asked for in Settings) and retries failed ones.
func (u *Uploader) Enqueue(path string, force bool) error {
	cfg := u.e.Config().Sharing
	ok := false
	err := u.ledger.Update(path, func(r *RecordingEntry) {
		up := r.Upload
		if force && up != nil && up.State == "done" && (up.Error != "" ||
			(!up.Posted && cfg.DiscordWebhook != "") || (!up.Playlisted && cfg.Playlist != "")) {
			// Already on YouTube: just do the playlist and Discord steps that
			// failed or weren't set up yet. The video isn't uploaded again.
			r.Upload.State, r.Upload.ExtraTries, r.Upload.NextTry = "queued", 0, time.Time{}
			ok = true
			return
		}
		if r.Upload != nil && (r.Upload.State == "done" || (r.Upload.State == "queued" && !force)) {
			ok = r.Upload.State == "queued"
			if ok && force {
				r.Upload.NextTry = time.Time{} // "Try again" on one waiting to retry: now
			}
			return
		}
		if !force && !cfg.wants(*r) {
			return
		}
		r.Upload = &UploadInfo{State: "queued"}
		ok = true
	})
	if err != nil {
		return err
	}
	if ok {
		u.Wake()
	}
	return nil
}

// Cancel stops a queued upload. A video already on YouTube stays there.
func (u *Uploader) Cancel(path string) error {
	return u.ledger.Update(path, func(r *RecordingEntry) {
		if r.Upload != nil && r.Upload.State == "queued" {
			r.Upload = nil
		}
	})
}

type UploadProgress struct {
	Path    string `json:"path"`
	Sent    int64  `json:"sent"`
	Total   int64  `json:"total"`
	Waiting string `json:"waiting"`
}

func (u *Uploader) Progress() UploadProgress {
	u.mu.Lock()
	defer u.mu.Unlock()
	return UploadProgress{Path: u.current, Sent: u.sent, Total: u.total, Waiting: u.waiting}
}

func (u *Uploader) setWaiting(why string) {
	u.mu.Lock()
	changed := u.waiting != why
	u.waiting = why
	u.mu.Unlock()
	if changed && why != "" {
		u.e.log.Printf("Uploads waiting: %s", why)
	}
}

// gate says why uploads shouldn't run right now ("" if they can).
func (u *Uploader) gate(cfg SharingConfig) string {
	s := u.e.Snapshot()
	if s.Recording {
		return "Paused during the match."
	}
	if cfg.WaitForWoWClosed && s.WowRunning {
		return "Waiting for WoW to close."
	}
	if acc := u.yt.Account(); !acc.Connected {
		if acc.Expired {
			return "The YouTube sign-in stopped working. Connect YouTube again."
		}
		return "Connect YouTube to start uploading."
	}
	return ""
}

// Run processes the queue until quit closes.
func (u *Uploader) Run(quit <-chan struct{}) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		u.step(quit)
		select {
		case <-quit:
			return
		case <-u.wake:
		case <-t.C:
		}
	}
}

func (u *Uploader) next() (RecordingEntry, bool) {
	var queued []RecordingEntry
	for _, r := range u.ledger.Entries() {
		if r.Upload != nil && r.Upload.State == "queued" && !u.now().Before(r.Upload.NextTry) {
			queued = append(queued, r)
		}
	}
	if len(queued) == 0 {
		return RecordingEntry{}, false
	}
	sort.Slice(queued, func(i, j int) bool { return queued[i].SavedAt.Before(queued[j].SavedAt) })
	return queued[0], true
}

func (u *Uploader) step(quit <-chan struct{}) {
	for {
		r, ok := u.next()
		if !ok {
			u.setWaiting("")
			return
		}
		cfg := u.e.Config().Sharing
		if why := u.gate(cfg); why != "" {
			u.setWaiting(why)
			return
		}
		u.setWaiting("")
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			select {
			case <-quit:
				cancel()
			case <-ctx.Done():
			}
		}()
		paused := u.process(ctx, r, cfg)
		cancel()
		select {
		case <-quit:
			return
		default:
		}
		if paused {
			return
		}
	}
}

// retryAfter backs off 1, 2, 4 … up to 60 minutes.
func retryAfter(attempts int) time.Duration {
	d := time.Minute << uint(min(attempts, 6))
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// nextPacificMidnight is when YouTube's daily limits reset.
func nextPacificMidnight(now time.Time) time.Time {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		loc = time.FixedZone("PT", -8*3600)
	}
	n := now.In(loc)
	return time.Date(n.Year(), n.Month(), n.Day()+1, 0, 5, 0, 0, loc)
}

// process uploads one recording as far as it can. It returns true if it
// stopped because uploads should pause (a match started, say).
func (u *Uploader) process(ctx context.Context, r RecordingEntry, cfg SharingConfig) (paused bool) {
	up := *r.Upload
	save := func() {
		_ = u.ledger.Update(r.Path, func(x *RecordingEntry) {
			if x.Upload != nil && x.Upload.State == "queued" {
				cp := up
				x.Upload = &cp
			}
		})
	}
	fail := func(msg string) {
		up.State, up.Error, up.Session = "failed", msg, ""
		save()
		u.e.log.Printf("Upload of %s failed: %s", filepath.Base(r.Path), msg)
		u.e.post(func() { u.e.notify("Upload failed", filepath.Base(r.Path)+": "+msg, true) })
	}
	later := func(err error, until time.Time) {
		up.Attempts++
		up.Error = err.Error()
		up.NextTry = until
		save()
		u.e.log.Printf("Upload of %s will be retried at %s: %v", filepath.Base(r.Path), until.Format("15:04"), err)
	}
	handle := func(err error) bool { // true: stop working on this one for now
		if err == nil {
			return false
		}
		if ctx.Err() != nil {
			return true
		}
		var ae *apiError
		switch {
		case errors.As(err, &ae) && ae.quota():
			later(errors.New("YouTube's daily upload limit was reached. It will carry on after midnight Pacific time"), nextPacificMidnight(u.now()))
		case errors.As(err, &ae) && !ae.retryable():
			fail(ae.Error())
		case errors.Is(err, errNotConnected) || strings.Contains(err.Error(), "sign-in stopped working"):
			up.Error = err.Error()
			save()
		default:
			later(err, u.now().Add(retryAfter(up.Attempts)))
		}
		return true
	}

	info, err := os.Stat(r.Path)
	if err != nil {
		fail("the recording isn't there any more")
		return false
	}
	size := info.Size()

	if up.VideoID == "" {
		f, err := os.Open(r.Path)
		if err != nil {
			fail("couldn't open the recording: " + err.Error())
			return false
		}
		defer f.Close()
		var offset int64
		if up.Session != "" {
			off, v, err := u.yt.UploadOffset(ctx, up.Session, size)
			switch {
			case errors.Is(err, errSessionGone):
				up.Session = ""
			case err != nil:
				handle(err)
				return false
			case v != nil:
				u.finished(&up, v, cfg, r)
			default:
				offset = off
			}
		}
		if up.VideoID == "" && up.Session == "" {
			title := videoTitle(cfg.TitleFormat, r)
			up.Title = title
			s, err := u.yt.StartUpload(ctx, VideoMeta{Title: title, Description: videoDescription(r), Privacy: cfg.Privacy,
				Tags: []string{"World of Warcraft", "WoW", "arena", r.Bracket}}, size, videoContentType(r.Path))
			if handle(err) {
				return false
			}
			up.Session, offset = s, 0
			save()
			u.e.log.Printf("Uploading %s to YouTube as %q.", filepath.Base(r.Path), title)
		}
		u.mu.Lock()
		u.current, u.sent, u.total = r.Path, offset, size
		u.mu.Unlock()
		defer func() {
			u.mu.Lock()
			u.current = ""
			u.mu.Unlock()
		}()
		buf := make([]byte, u.chunkSize)
		for up.VideoID == "" {
			if why := u.gate(cfg); why != "" {
				u.setWaiting(why)
				return true
			}
			n, err := f.ReadAt(buf[:min(int64(len(buf)), size-offset)], offset)
			if err != nil && err != io.EOF {
				fail("couldn't read the recording: " + err.Error())
				return false
			}
			next, v, err := u.yt.UploadChunk(ctx, up.Session, buf[:n], offset, size, u.limiter(cfg))
			if errors.Is(err, errSessionGone) {
				up.Session = ""
				save()
				return false // start again on the next pass
			}
			if handle(err) {
				return false
			}
			if v != nil {
				u.finished(&up, v, cfg, r)
				break
			}
			offset = next // YouTube says how much it kept; carry on from there
			u.mu.Lock()
			u.sent = offset
			u.mu.Unlock()
		}
		up.Session, up.Attempts, up.Error = "", 0, ""
		save()
	}

	// After the upload: playlist and Discord. These don't hold the queue up for long.
	extraFailed := false
	if cfg.Playlist != "" && !up.Playlisted {
		if err := u.addToPlaylist(ctx, cfg, up.VideoID); err != nil {
			u.e.log.Printf("Couldn't add %s to the playlist %q: %v", up.VideoID, cfg.Playlist, err)
			up.Error = "Uploaded, but couldn't add it to the playlist: " + err.Error()
			extraFailed = true
		} else {
			up.Playlisted = true
			u.e.log.Printf("Added %s to the playlist %q.", up.VideoID, cfg.Playlist)
		}
	}
	if cfg.DiscordWebhook != "" && !up.Posted {
		if err := u.postDiscord(ctx, cfg.DiscordWebhook, r, up); err != nil {
			u.e.log.Printf("Couldn't post %s to Discord: %v", up.VideoID, err)
			up.Error = "Uploaded, but couldn't post it to Discord: " + err.Error()
			extraFailed = true
		} else {
			up.Posted = true
			u.e.log.Printf("Posted %s to Discord.", up.URL)
		}
	}
	if extraFailed && up.ExtraTries < 4 {
		up.ExtraTries++
		up.NextTry = u.now().Add(retryAfter(up.ExtraTries))
		save()
		return false
	}
	if !extraFailed {
		up.Error = ""
	}
	up.State = "done"
	up.NextTry = time.Time{}
	_ = u.ledger.Update(r.Path, func(x *RecordingEntry) { cp := up; x.Upload = &cp })
	return false
}

func (u *Uploader) finished(up *UploadInfo, v *ytVideo, cfg SharingConfig, r RecordingEntry) {
	up.VideoID = v.ID
	up.URL = "https://youtu.be/" + v.ID
	up.Privacy = v.Status.Privacy
	u.e.log.Printf("Uploaded %s: %s (%s).", filepath.Base(r.Path), up.URL, up.Privacy)
	if up.Privacy != "" && up.Privacy != cfg.Privacy {
		msg := fmt.Sprintf("YouTube made %q %s instead of %s. You can change it on YouTube Studio.", up.Title, up.Privacy, cfg.Privacy)
		u.e.log.Printf("%s", msg)
		u.e.post(func() { u.e.notify("Uploaded to YouTube", msg, true) })
		return
	}
	title := up.Title
	u.e.post(func() { u.e.notify("Uploaded to YouTube", title, false) })
}

// addToPlaylist adds the video, finding or making the playlist the first
// time. The playlist's ID is remembered, so a restart never makes a second
// one with the same name (YouTube can take a while to list a new playlist).
// YouTube sometimes refuses with "The operation was aborted" (a 409) while
// it's still busy with a new video or playlist, so that's retried a few
// times within the next minute before giving up for now.
func (u *Uploader) addToPlaylist(ctx context.Context, cfg SharingConfig, videoID string) error {
	var err error
	for attempt := 0; ; attempt++ {
		id := u.ledger.Playlist(cfg.Playlist)
		if id == "" {
			privacy := cfg.Privacy
			if privacy == "" {
				privacy = "unlisted"
			}
			id, err = u.yt.EnsurePlaylist(ctx, cfg.Playlist, privacy)
			if err != nil {
				return err
			}
			u.ledger.SetPlaylist(cfg.Playlist, id)
		}
		err = u.yt.AddToPlaylist(ctx, id, videoID)
		var ae *apiError
		if err == nil || !errors.As(err, &ae) {
			return err
		}
		if ae.Status == 404 && ae.Reason == "playlistNotFound" {
			u.ledger.SetPlaylist(cfg.Playlist, "") // deleted on YouTube: make it again
		} else if ae.Status != 409 && !ae.retryable() {
			return err
		}
		if attempt >= len(u.quickRetries) {
			return err
		}
		u.e.log.Printf("YouTube refused to add %s to the playlist (%v); trying again in %s.", videoID, err, u.quickRetries[attempt])
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.quickRetries[attempt]):
		}
	}
}

// ---------------------------------------------------------------------------
// Speed limit
// ---------------------------------------------------------------------------

type limitedReader struct {
	r     io.Reader
	rate  float64 // bytes per second
	start time.Time
	n     int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if len(p) > 64<<10 {
		p = p[:64<<10]
	}
	n, err := l.r.Read(p)
	l.n += int64(n)
	want := time.Duration(float64(l.n) / l.rate * float64(time.Second))
	if ahead := want - time.Since(l.start); ahead > 0 {
		time.Sleep(ahead)
	}
	return n, err
}

func (u *Uploader) limiter(cfg SharingConfig) func(io.Reader) io.Reader {
	if cfg.MaxUploadMbps <= 0 {
		return nil
	}
	rate := cfg.MaxUploadMbps * 1e6 / 8
	return func(r io.Reader) io.Reader { return &limitedReader{r: r, rate: rate, start: time.Now()} }
}

// ---------------------------------------------------------------------------
// Discord
// ---------------------------------------------------------------------------

func discordMessage(r RecordingEntry, up UploadInfo) string {
	title := up.Title
	if title == "" {
		title = filepath.Base(r.Path)
	}
	return fmt.Sprintf("**%s**\n%s", title, up.URL)
}

func (u *Uploader) postDiscord(ctx context.Context, webhook string, r RecordingEntry, up UploadInfo) error {
	return sendDiscord(ctx, u.http, webhook, discordMessage(r, up))
}

func sendDiscord(ctx context.Context, client *http.Client, webhook, content string) error {
	body, _ := json.Marshal(map[string]any{"username": "Arena Recorder", "content": content,
		"allowed_mentions": map[string]any{"parse": []string{}}})
	req, err := http.NewRequestWithContext(ctx, "POST", webhook, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if resp.StatusCode == 404 || resp.StatusCode == 401 {
			return errors.New("Discord doesn't recognise that webhook. It may have been deleted; copy it again from the channel's Integrations settings")
		}
		return fmt.Errorf("Discord answered %s %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}
