package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGoogle plays Google's sign-in, YouTube's API and upload endpoints.
type fakeGoogle struct {
	srv *httptest.Server
	t   *testing.T

	mu          sync.Mutex
	challenge   string // from the auth URL
	refresh     string
	access      string
	accessValid bool
	revoked     []string
	refreshes   int

	sessions  map[string]*fakeSession
	videos    map[string][]byte // id -> content
	meta      map[string]map[string]any
	playlists map[string]string   // id -> title
	items     map[string][]string // playlist -> videos
	privacy   string              // if set, YouTube "decides" this privacy
	failChunk int                 // fail the Nth chunk PUT (1-based) with 503, once
	chunks    int
	quotaNext bool // next upload start fails with quotaExceeded
	noChannel bool
	abortAdds int  // refuse this many playlist adds with 409 "The operation was aborted."
	listDelay bool // new playlists don't show up in the list (YouTube can be slow)
	listed    map[string]bool
	plCount   int
}

type fakeSession struct {
	size int64
	data []byte
	meta map[string]any
	done string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	g := &fakeGoogle{t: t, sessions: map[string]*fakeSession{}, videos: map[string][]byte{},
		meta: map[string]map[string]any{}, playlists: map[string]string{}, items: map[string][]string{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGoogle) endpoints() YouTubeEndpoints {
	return YouTubeEndpoints{AuthURL: g.srv.URL + "/auth", TokenURL: g.srv.URL + "/token", RevokeURL: g.srv.URL + "/revoke",
		APIBase: g.srv.URL + "/yt", UploadBase: g.srv.URL + "/upload"}
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, code int, reason, msg string) {
	jsonOut(w, code, map[string]any{"error": map[string]any{"code": code, "message": msg, "errors": []map[string]any{{"reason": reason}}}})
}

func (g *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	authed := func() bool {
		if r.Header.Get("Authorization") != "Bearer "+g.access || !g.accessValid {
			apiErr(w, 401, "authError", "Invalid Credentials")
			return false
		}
		return true
	}
	switch {
	case r.URL.Path == "/token":
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "id.apps.googleusercontent.com" || r.Form.Get("client_secret") != "secret" {
			jsonOut(w, 401, map[string]any{"error": "invalid_client"})
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
				jsonOut(w, 400, map[string]any{"error": "invalid_grant", "error_description": "Bad code"})
				return
			}
			g.refresh, g.access, g.accessValid = "refresh-1", "access-1", true
			jsonOut(w, 200, map[string]any{"access_token": g.access, "refresh_token": g.refresh, "expires_in": 3600})
		case "refresh_token":
			if r.Form.Get("refresh_token") != g.refresh || g.refresh == "" {
				jsonOut(w, 400, map[string]any{"error": "invalid_grant", "error_description": "Token has been expired or revoked."})
				return
			}
			g.refreshes++
			g.access, g.accessValid = fmt.Sprintf("access-%d", g.refreshes+1), true
			jsonOut(w, 200, map[string]any{"access_token": g.access, "expires_in": 3600})
		}
	case r.URL.Path == "/revoke":
		_ = r.ParseForm()
		g.revoked = append(g.revoked, r.Form.Get("token"))
		g.refresh = ""
	case r.URL.Path == "/yt/channels":
		if !authed() {
			return
		}
		if g.noChannel {
			jsonOut(w, 200, map[string]any{"items": []any{}})
			return
		}
		jsonOut(w, 200, map[string]any{"items": []any{map[string]any{"id": "UC1", "snippet": map[string]any{"title": "Cileb"}}}})
	case r.URL.Path == "/yt/playlists" && r.Method == "GET":
		if !authed() {
			return
		}
		var items []any
		for id, title := range g.playlists {
			if g.listDelay && !g.listed[id] {
				continue
			}
			items = append(items, map[string]any{"id": id, "snippet": map[string]any{"title": title}})
		}
		jsonOut(w, 200, map[string]any{"items": items})
	case r.URL.Path == "/yt/playlists" && r.Method == "POST":
		if !authed() {
			return
		}
		var body struct {
			Snippet struct {
				Title string `json:"title"`
			} `json:"snippet"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.plCount++
		id := fmt.Sprintf("PL%d", g.plCount)
		g.playlists[id] = body.Snippet.Title
		jsonOut(w, 200, map[string]any{"id": id})
	case r.URL.Path == "/yt/playlistItems":
		if !authed() {
			return
		}
		var body struct {
			Snippet struct {
				PlaylistID string `json:"playlistId"`
				Resource   struct {
					VideoID string `json:"videoId"`
				} `json:"resourceId"`
			} `json:"snippet"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := g.playlists[body.Snippet.PlaylistID]; !ok {
			apiErr(w, 404, "playlistNotFound", "The playlist identified with the request's playlistId parameter cannot be found.")
			return
		}
		if g.abortAdds > 0 {
			g.abortAdds--
			apiErr(w, 409, "ABORTED", "The operation was aborted.")
			return
		}
		g.items[body.Snippet.PlaylistID] = append(g.items[body.Snippet.PlaylistID], body.Snippet.Resource.VideoID)
		jsonOut(w, 200, map[string]any{"id": "item"})
	case r.URL.Path == "/upload/videos":
		if !authed() {
			return
		}
		if g.quotaNext {
			g.quotaNext = false
			apiErr(w, 403, "quotaExceeded", "The request cannot be completed because you have exceeded your quota.")
			return
		}
		if r.URL.Query().Get("uploadType") != "resumable" {
			apiErr(w, 400, "badRequest", "not resumable")
			return
		}
		size, _ := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
		var meta map[string]any
		_ = json.NewDecoder(r.Body).Decode(&meta)
		id := fmt.Sprintf("s%d", len(g.sessions)+1)
		g.sessions[id] = &fakeSession{size: size, meta: meta}
		w.Header().Set("Location", g.srv.URL+"/session/"+id)
		w.WriteHeader(200)
	case strings.HasPrefix(r.URL.Path, "/session/"):
		if !authed() {
			return
		}
		s := g.sessions[strings.TrimPrefix(r.URL.Path, "/session/")]
		if s == nil {
			w.WriteHeader(404)
			return
		}
		cr := r.Header.Get("Content-Range")
		reply := func() {
			if s.done != "" {
				st := map[string]any{"privacyStatus": s.meta["status"].(map[string]any)["privacyStatus"], "uploadStatus": "uploaded"}
				if g.privacy != "" {
					st["privacyStatus"] = g.privacy
				}
				jsonOut(w, 201, map[string]any{"id": s.done, "status": st})
				return
			}
			if len(s.data) > 0 {
				w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.data)-1))
			}
			w.WriteHeader(308)
		}
		if strings.HasPrefix(cr, "bytes */") {
			reply()
			return
		}
		g.chunks++
		if g.failChunk == g.chunks {
			g.failChunk = 0
			io.Copy(io.Discard, r.Body)
			apiErr(w, 503, "backendError", "Backend Error")
			return
		}
		var start, end, total int64
		if _, err := fmt.Sscanf(cr, "bytes %d-%d/%d", &start, &end, &total); err != nil || total != s.size {
			apiErr(w, 400, "badRequest", "bad range "+cr)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if start != int64(len(s.data)) || int64(len(body)) != end-start+1 {
			apiErr(w, 400, "badRequest", fmt.Sprintf("chunk at %d but have %d", start, len(s.data)))
			return
		}
		s.data = append(s.data, body...)
		if int64(len(s.data)) == s.size {
			id := fmt.Sprintf("vid%d", len(g.videos)+1)
			g.videos[id] = s.data
			g.meta[id] = s.meta
			s.done = id
		}
		reply()
	default:
		http.NotFound(w, r)
	}
}

// connect signs a YouTube client in through the fake.
func (g *fakeGoogle) connect(t *testing.T, y *YouTube) {
	t.Helper()
	y.SetClient("id.apps.googleusercontent.com", "secret")
	authURL, err := y.BeginAuth("http://127.0.0.1:9/oauth")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	for _, k := range []string{"client_id", "redirect_uri", "state", "code_challenge", "scope"} {
		if q.Get(k) == "" {
			t.Fatalf("auth URL lacks %s: %s", k, authURL)
		}
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("access_type") != "offline" {
		t.Fatalf("auth URL: %s", authURL)
	}
	g.mu.Lock()
	g.challenge = q.Get("code_challenge")
	g.mu.Unlock()
	if err := y.FinishAuth(context.Background(), q.Get("state"), "good-code"); err != nil {
		t.Fatal(err)
	}
}

func TestYouTubeSignIn(t *testing.T) {
	g := newFakeGoogle(t)
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "youtube.token")
	y := NewYouTube(tokPath, g.endpoints())
	if y.Account().Configured {
		t.Fatal("configured without a client")
	}
	if _, err := y.BeginAuth("x"); err == nil {
		t.Fatal("sign-in started without a client")
	}
	g.connect(t, y)
	if a := y.Account(); !a.Connected || a.Channel != "Cileb" {
		t.Fatalf("account: %+v", a)
	}
	// A stale or forged redirect is refused.
	if err := y.FinishAuth(context.Background(), "made-up", "good-code"); err == nil {
		t.Fatal("accepted an unknown state")
	}

	// The sign-in survives a restart.
	y2 := NewYouTube(tokPath, g.endpoints())
	y2.SetClient("id.apps.googleusercontent.com", "secret")
	if a := y2.Account(); !a.Connected || a.Channel != "Cileb" {
		t.Fatalf("after restart: %+v", a)
	}
	// Expired access token: refreshed by itself.
	g.mu.Lock()
	g.accessValid = false
	g.mu.Unlock()
	if _, err := y2.EnsurePlaylist(context.Background(), "Arena", "unlisted"); err != nil {
		t.Fatal(err)
	}
	if g.refreshes != 1 {
		t.Fatalf("refreshes: %d", g.refreshes)
	}
	// Access withdrawn on Google's side: reported as needing a reconnect.
	g.mu.Lock()
	g.refresh, g.accessValid = "", false
	g.mu.Unlock()
	_, err := y2.EnsurePlaylist(context.Background(), "Arena", "unlisted")
	if err == nil || !strings.Contains(err.Error(), "Connect YouTube again") {
		t.Fatalf("withdrawn: %v", err)
	}
	if a := y2.Account(); a.Connected || !a.Expired {
		t.Fatalf("after withdrawal: %+v", a)
	}

	// A different client ID drops the old sign-in.
	g.connect(t, y)
	y.SetClient("other.apps.googleusercontent.com", "secret")
	if y.Account().Connected {
		t.Fatal("kept a sign-in from another client")
	}
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatal("token file left behind")
	}

	// Disconnect revokes it with Google.
	g.connect(t, y)
	y.Disconnect(context.Background())
	if y.Account().Connected || len(g.revoked) == 0 {
		t.Fatal("not disconnected")
	}

	// Account without a channel.
	g.mu.Lock()
	g.noChannel = true
	g.mu.Unlock()
	y.SetClient("id.apps.googleusercontent.com", "secret")
	authURL, _ := y.BeginAuth("http://127.0.0.1:9/oauth")
	u, _ := url.Parse(authURL)
	g.mu.Lock()
	g.challenge = u.Query().Get("code_challenge")
	g.mu.Unlock()
	if err := y.FinishAuth(context.Background(), u.Query().Get("state"), "good-code"); err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("no channel: %v", err)
	}
}

func TestVideoTitle(t *testing.T) {
	at := time.Date(2026, 11, 28, 19, 45, 0, 0, time.Local)
	r := RecordingEntry{Bracket: "3v3", Matchup: "RMP vs Cupid", Result: "loss", SavedAt: at, Rated: true}
	cases := map[string]string{
		"":                                 "3v3 · RMP vs Cupid · Loss · Nov 28, 2026",
		"{bracket} - {matchup} ({result})": "3v3 - RMP vs Cupid (Loss)",
		"{matchup} | {date} {time}":        "RMP vs Cupid | Nov 28, 2026 7:45 PM",
		"<b>{bracket}</b>":                 "b3v3/b",
		"Just text":                        "Just text",
	}
	for f, want := range cases {
		if got := videoTitle(f, r); got != want {
			t.Errorf("%q: got %q want %q", f, got, want)
		}
	}
	// Solo Shuffle has no matchup or result: no dangling separators.
	sh := RecordingEntry{Bracket: "Rated Solo Shuffle", SavedAt: at, Rated: true}
	if got := videoTitle("", sh); got != "Rated Solo Shuffle · Nov 28, 2026" {
		t.Errorf("shuffle: %q", got)
	}
	if got := videoTitle("{matchup} · {result}", sh); !strings.HasPrefix(got, "Arena match") {
		t.Errorf("empty: %q", got)
	}
	long := videoTitle(strings.Repeat("x", 300), r)
	if len([]rune(long)) != 100 {
		t.Errorf("long title: %d", len([]rune(long)))
	}
}

func TestSharingWants(t *testing.T) {
	c := SharingConfig{}
	if !c.wants(RecordingEntry{Bracket: "3v3", Rated: true}) || c.wants(RecordingEntry{Bracket: "Skirmish 2v2"}) {
		t.Fatal("defaults")
	}
	c = SharingConfig{Brackets: []string{"3v3"}, UploadSkirmish: true}
	if c.wants(RecordingEntry{Bracket: "2v2", Rated: true}) || !c.wants(RecordingEntry{Bracket: "3V3", Rated: true}) || !c.wants(RecordingEntry{Bracket: "x"}) {
		t.Fatal("filtered")
	}
}

// ---------------------------------------------------------------------------
// The queue, end to end
// ---------------------------------------------------------------------------

type fakeDiscord struct {
	srv  *httptest.Server
	mu   sync.Mutex
	msgs []string
	fail int // fail this many posts first
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	d := &fakeDiscord{}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.fail > 0 {
			d.fail--
			w.WriteHeader(500)
			return
		}
		var body struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.msgs = append(d.msgs, body.Content)
		w.WriteHeader(204)
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeDiscord) messages() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.msgs...)
}

type uploadRig struct {
	e       *Engine
	g       *fakeGoogle
	d       *fakeDiscord
	videos  string
	clock   *time.Time
	clockMu *sync.Mutex
	notes   *[]string
}

func newUploadRig(t *testing.T, edit func(*SharingConfig)) *uploadRig {
	tmp := t.TempDir()
	videos := filepath.Join(tmp, "Videos")
	_ = os.MkdirAll(videos, 0o755)
	g := newFakeGoogle(t)
	d := newFakeDiscord(t)
	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	cfg.Sharing = defaultSharing()
	cfg.Sharing.YouTube = true
	cfg.Sharing.ClientID, cfg.Sharing.ClientSecret = "id.apps.googleusercontent.com", "secret"
	cfg.Sharing.DiscordWebhook = d.srv.URL + "/api/webhooks/1/x"
	if edit != nil {
		edit(&cfg.Sharing)
	}
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.YouTubeEndpoints = g.endpoints()
	var mu sync.Mutex
	notes := []string{}
	e.Notify = func(title, body string) { mu.Lock(); notes = append(notes, title+": "+body); mu.Unlock() }
	e.Start()
	t.Cleanup(e.Shutdown)
	e.uploads.chunkSize = 256 << 10
	clock := time.Now()
	var cmu sync.Mutex
	e.uploads.now = func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	g.connect(t, e.YT)
	return &uploadRig{e: e, g: g, d: d, videos: videos, clock: &clock, clockMu: &cmu, notes: &notes}
}

func (r *uploadRig) advance(d time.Duration) {
	r.clockMu.Lock()
	*r.clock = r.clock.Add(d)
	r.clockMu.Unlock()
	r.e.uploads.Wake()
}

func (r *uploadRig) addRecording(t *testing.T, name string, size int, m RecordingEntry) RecordingEntry {
	t.Helper()
	p := filepath.Join(r.videos, name)
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i * 7)
	}
	_ = os.WriteFile(p, data, 0o644)
	m.Path, m.Size = p, int64(size)
	if m.SavedAt.IsZero() {
		m.SavedAt = time.Now()
	}
	r.e.ledger.Add(m)
	return m
}

func (r *uploadRig) entry(path string) RecordingEntry {
	for _, x := range r.e.ledger.Entries() {
		if x.Path == path {
			return x
		}
	}
	return RecordingEntry{}
}

func TestUploadEndToEnd(t *testing.T) {
	rig := newUploadRig(t, nil)
	rec := rig.addRecording(t, "a.mkv", 700<<10, RecordingEntry{Bracket: "3v3", Rated: true, Matchup: "RMP vs Cupid", Result: "win"})
	if err := rig.e.uploads.Enqueue(rec.Path, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "uploaded", 5*time.Second, func() bool {
		e := rig.entry(rec.Path)
		return e.Upload != nil && e.Upload.State == "done"
	})
	up := rig.entry(rec.Path).Upload
	want, _ := os.ReadFile(rec.Path)
	rig.g.mu.Lock()
	got := rig.g.videos[up.VideoID]
	meta := rig.g.meta[up.VideoID]
	pl := rig.g.playlists
	items := rig.g.items
	rig.g.mu.Unlock()
	if !bytes.Equal(got, want) {
		t.Fatalf("uploaded %d bytes, file is %d", len(got), len(want))
	}
	if up.URL != "https://youtu.be/"+up.VideoID || up.Privacy != "unlisted" || !up.Playlisted || !up.Posted {
		t.Fatalf("entry: %+v", up)
	}
	sn := meta["snippet"].(map[string]any)
	if sn["title"] != "3v3 · RMP vs Cupid · Win · "+rec.SavedAt.Format("Jan 2, 2006") || sn["categoryId"] != "20" {
		t.Fatalf("meta: %v", sn)
	}
	if meta["status"].(map[string]any)["privacyStatus"] != "unlisted" {
		t.Fatal("privacy not sent")
	}
	if len(pl) != 1 || pl["PL1"] != "Arena Recorder" || len(items["PL1"]) != 1 {
		t.Fatalf("playlist: %v %v", pl, items)
	}
	if msgs := rig.d.messages(); len(msgs) != 1 || !strings.Contains(msgs[0], up.URL) || !strings.Contains(msgs[0], "RMP vs Cupid") {
		t.Fatalf("discord: %v", msgs)
	}

	// A second one reuses the playlist.
	rec2 := rig.addRecording(t, "b.mkv", 1000, RecordingEntry{Bracket: "2v2", Rated: true})
	_ = rig.e.uploads.Enqueue(rec2.Path, false)
	waitFor(t, "second", 5*time.Second, func() bool { e := rig.entry(rec2.Path); return e.Upload != nil && e.Upload.State == "done" })
	rig.g.mu.Lock()
	n := len(rig.g.playlists)
	ni := len(rig.g.items["PL1"])
	rig.g.mu.Unlock()
	if n != 1 || ni != 2 {
		t.Fatalf("playlists %d items %d", n, ni)
	}
	// Enqueueing a finished one does nothing.
	_ = rig.e.uploads.Enqueue(rec.Path, true)
	if rig.entry(rec.Path).Upload.State != "done" {
		t.Fatal("re-queued a finished upload")
	}
}

func TestUploadResumesAfterFailure(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.Playlist = ""; c.DiscordWebhook = "" })
	rig.g.mu.Lock()
	rig.g.failChunk = 2
	rig.g.mu.Unlock()
	rec := rig.addRecording(t, "big.mkv", 900<<10, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(rec.Path, false)
	waitFor(t, "retry scheduled", 5*time.Second, func() bool {
		e := rig.entry(rec.Path)
		return e.Upload != nil && e.Upload.Attempts == 1 && e.Upload.Session != ""
	})
	if e := rig.entry(rec.Path); e.Upload.State != "queued" || e.Upload.Error == "" {
		t.Fatalf("after failure: %+v", e.Upload)
	}
	rig.advance(2 * time.Minute)
	waitFor(t, "finished", 5*time.Second, func() bool { e := rig.entry(rec.Path); return e.Upload.State == "done" })
	want, _ := os.ReadFile(rec.Path)
	rig.g.mu.Lock()
	got := rig.g.videos[rig.entry(rec.Path).Upload.VideoID]
	sessions := len(rig.g.sessions)
	rig.g.mu.Unlock()
	if !bytes.Equal(got, want) || sessions != 1 {
		t.Fatalf("resumed upload: %d of %d bytes, %d sessions", len(got), len(want), sessions)
	}
}

func TestUploadQuotaWaitsForTomorrow(t *testing.T) {
	rig := newUploadRig(t, nil)
	rig.g.mu.Lock()
	rig.g.quotaNext = true
	rig.g.mu.Unlock()
	rec := rig.addRecording(t, "q.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(rec.Path, false)
	waitFor(t, "waiting", 5*time.Second, func() bool { e := rig.entry(rec.Path); return e.Upload != nil && e.Upload.Attempts == 1 })
	up := rig.entry(rec.Path).Upload
	if !strings.Contains(up.Error, "daily upload limit") || up.NextTry.Sub(time.Now()) < time.Minute {
		t.Fatalf("quota: %+v", up)
	}
	loc, _ := time.LoadLocation("America/Los_Angeles")
	if nt := up.NextTry.In(loc); nt.Hour() != 0 || nt.Minute() != 5 {
		t.Fatalf("next try %v", nt)
	}
	rig.advance(up.NextTry.Sub(time.Now()) + time.Minute)
	waitFor(t, "done next day", 5*time.Second, func() bool { return rig.entry(rec.Path).Upload.State == "done" })
}

func TestUploadPausesDuringMatches(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.WaitForWoWClosed = false })
	rig.e.update(func(s *Status) { s.Recording = true })
	rec := rig.addRecording(t, "p.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(rec.Path, false)
	waitFor(t, "paused", 3*time.Second, func() bool { return rig.e.uploads.Progress().Waiting != "" })
	time.Sleep(200 * time.Millisecond)
	rig.g.mu.Lock()
	n := len(rig.g.sessions)
	rig.g.mu.Unlock()
	if n != 0 || !strings.Contains(rig.e.uploads.Progress().Waiting, "match") {
		t.Fatalf("uploaded during a match: %d %q", n, rig.e.uploads.Progress().Waiting)
	}
	rig.e.update(func(s *Status) { s.Recording = false })
	rig.e.uploads.Wake()
	waitFor(t, "done after the match", 5*time.Second, func() bool { return rig.entry(rec.Path).Upload.State == "done" })

	// "Wait until WoW is closed".
	rig.e.post(func() { rig.e.cfg.Sharing.WaitForWoWClosed = true })
	rig.e.update(func(s *Status) { s.WowRunning = true })
	rec2 := rig.addRecording(t, "p2.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(rec2.Path, false)
	waitFor(t, "waiting for WoW", 3*time.Second, func() bool { return strings.Contains(rig.e.uploads.Progress().Waiting, "WoW") })
	rig.e.update(func(s *Status) { s.WowRunning = false })
	rig.e.uploads.Wake()
	waitFor(t, "done after WoW closed", 5*time.Second, func() bool { return rig.entry(rec2.Path).Upload.State == "done" })
}

func TestUploadPrivacyOverrideAndDiscordRetry(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.Playlist = "" })
	rig.g.mu.Lock()
	rig.g.privacy = "private"
	rig.g.mu.Unlock()
	rig.d.mu.Lock()
	rig.d.fail = 1
	rig.d.mu.Unlock()
	rec := rig.addRecording(t, "v.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true, Matchup: "X vs Y"})
	_ = rig.e.uploads.Enqueue(rec.Path, false)
	waitFor(t, "uploaded, Discord pending", 5*time.Second, func() bool {
		e := rig.entry(rec.Path)
		return e.Upload != nil && e.Upload.VideoID != "" && e.Upload.ExtraTries == 1
	})
	if e := rig.entry(rec.Path); e.Upload.State != "queued" || !strings.Contains(e.Upload.Error, "Discord") {
		t.Fatalf("discord retry: %+v", e.Upload)
	}
	rig.advance(5 * time.Minute)
	waitFor(t, "posted", 5*time.Second, func() bool { return rig.entry(rec.Path).Upload.State == "done" })
	rig.g.mu.Lock()
	vids := len(rig.g.videos)
	rig.g.mu.Unlock()
	if vids != 1 || len(rig.d.messages()) != 1 {
		t.Fatalf("videos %d, messages %d", vids, len(rig.d.messages()))
	}
	if up := rig.entry(rec.Path).Upload; up.Privacy != "private" || up.Error != "" {
		t.Fatalf("entry: %+v", up)
	}
	found := false
	for _, n := range *rig.notes {
		if strings.Contains(n, "private instead of unlisted") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no warning about privacy: %v", *rig.notes)
	}
}

func TestUploadFiltersAndFailures(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.Brackets = []string{"3v3"} })
	skirm := rig.addRecording(t, "s.mkv", 100, RecordingEntry{Bracket: "Skirmish"})
	two := rig.addRecording(t, "2.mkv", 100, RecordingEntry{Bracket: "2v2", Rated: true})
	_ = rig.e.uploads.Enqueue(skirm.Path, false)
	_ = rig.e.uploads.Enqueue(two.Path, false)
	if rig.entry(skirm.Path).Upload != nil || rig.entry(two.Path).Upload != nil {
		t.Fatal("queued matches the settings leave out")
	}
	// Asked for by hand: uploaded anyway.
	_ = rig.e.uploads.Enqueue(two.Path, true)
	waitFor(t, "manual upload", 5*time.Second, func() bool { e := rig.entry(two.Path); return e.Upload != nil && e.Upload.State == "done" })

	// File deleted before it could go up: failed, with a reason.
	gone := rig.addRecording(t, "gone.mkv", 100, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = os.Remove(gone.Path)
	_ = rig.e.uploads.Enqueue(gone.Path, false)
	waitFor(t, "failed", 5*time.Second, func() bool { e := rig.entry(gone.Path); return e.Upload != nil && e.Upload.State == "failed" })

	// Cleanup never deletes something still waiting to upload.
	rig.e.update(func(s *Status) { s.Recording = true })
	old := rig.addRecording(t, "old.mkv", 100, RecordingEntry{Bracket: "3v3", Rated: true, SavedAt: time.Now().AddDate(0, 0, -90)})
	_ = rig.e.uploads.Enqueue(old.Path, false)
	p := PlanCleanup(rig.e.ledger.Entries(), CleanupConfig{Enabled: true, MaxAgeDays: 30}, time.Now())
	for _, d := range p.Delete {
		if d.Path == old.Path {
			t.Fatal("cleanup would delete a recording waiting to upload")
		}
	}
	// Cancel takes it off the queue.
	_ = rig.e.uploads.Cancel(old.Path)
	if rig.entry(old.Path).Upload != nil {
		t.Fatal("not cancelled")
	}
}

// A saved recording goes on the queue by itself.
func TestNewRecordingQueued(t *testing.T) {
	rig := newUploadRig(t, nil)
	p := filepath.Join(rig.videos, "new.mkv")
	_ = os.WriteFile(p, []byte("video"), 0o644)
	rig.e.post(func() {
		rig.e.recordSaved(p, Match{Bracket: "3v3", Rated: true, StartedAt: time.Now(), Matchup: "A vs B", Result: "loss"})
	})
	waitFor(t, "uploaded", 5*time.Second, func() bool { e := rig.entry(p); return e.Upload != nil && e.Upload.State == "done" })
}

func TestDiscordWebhookPattern(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://discord.com/api/webhooks/123456/abc-DEF_9": true,
		"https://canary.discord.com/api/webhooks/1/x":       true,
		"https://discordapp.com/api/webhooks/1/x":           true,
		"http://discord.com/api/webhooks/1/x":               false,
		"https://evil.com/api/webhooks/1/x":                 false,
		"https://discord.com.evil.com/api/webhooks/1/x":     false,
		"https://discord.com/api/webhooks/1/x?wait=true":    false,
	} {
		if discordWebhookURL.MatchString(u) != ok {
			t.Errorf("%s: want %v", u, ok)
		}
	}
}

// YouTube's "The operation was aborted" on a playlist add is retried within
// seconds; a restart reuses the playlist instead of making a second one; a
// playlist deleted on YouTube is made again.
func TestPlaylistAddRetriesAndMemory(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.DiscordWebhook = "" })
	rig.e.uploads.quickRetries = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	rig.g.mu.Lock()
	rig.g.abortAdds = 2
	rig.g.listDelay = true
	rig.g.mu.Unlock()
	a := rig.addRecording(t, "a.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(a.Path, false)
	waitFor(t, "added after retries", 5*time.Second, func() bool { e := rig.entry(a.Path); return e.Upload != nil && e.Upload.State == "done" })
	if up := rig.entry(a.Path).Upload; !up.Playlisted || up.Error != "" {
		t.Fatalf("entry: %+v", up)
	}

	// "Restart": a new uploader on the same list. The new playlist still isn't
	// listed by YouTube, but it's remembered, so no second playlist.
	rig.e.uploads = NewUploader(rig.e, rig.e.YT, OpenLedger(rig.e.ledger.path))
	rig.e.uploads.chunkSize = 256 << 10
	rig.e.uploads.quickRetries = []time.Duration{10 * time.Millisecond}
	go rig.e.uploads.Run(rig.e.quit)
	b := rig.addRecording(t, "b.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	rig.e.uploads.ledger.Add(rig.entry(b.Path))
	_ = rig.e.uploads.Enqueue(b.Path, false)
	waitFor(t, "second upload", 5*time.Second, func() bool {
		for _, x := range rig.e.uploads.ledger.Entries() {
			if x.Path == b.Path && x.Upload != nil && x.Upload.State == "done" {
				return true
			}
		}
		return false
	})
	rig.g.mu.Lock()
	n, items := len(rig.g.playlists), len(rig.g.items["PL1"])
	rig.g.mu.Unlock()
	if n != 1 || items != 2 {
		t.Fatalf("playlists %d, items %d", n, items)
	}

	// The playlist was deleted on YouTube: made again.
	rig.g.mu.Lock()
	delete(rig.g.playlists, "PL1")
	rig.g.mu.Unlock()
	c := rig.addRecording(t, "c.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	rig.e.uploads.ledger.Add(rig.entry(c.Path))
	_ = rig.e.uploads.Enqueue(c.Path, false)
	waitFor(t, "third upload", 5*time.Second, func() bool {
		for _, x := range rig.e.uploads.ledger.Entries() {
			if x.Path == c.Path && x.Upload != nil && x.Upload.State == "done" {
				return x.Upload.Playlisted
			}
		}
		return false
	})
	rig.g.mu.Lock()
	defer rig.g.mu.Unlock()
	if len(rig.g.playlists) != 1 || len(rig.g.items["PL2"]) != 1 {
		t.Fatalf("after deletion: %v %v", rig.g.playlists, rig.g.items)
	}
}

// When the playlist step gives up, "Try again" retries just that step.
func TestRetryPlaylistOnly(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.DiscordWebhook = "" })
	rig.e.uploads.quickRetries = nil
	rig.g.mu.Lock()
	rig.g.abortAdds = 100
	rig.g.mu.Unlock()
	a := rig.addRecording(t, "a.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true})
	_ = rig.e.uploads.Enqueue(a.Path, false)
	for i := 0; i < 6; i++ {
		waitFor(t, "attempt", 5*time.Second, func() bool {
			e := rig.entry(a.Path)
			return e.Upload != nil && (e.Upload.ExtraTries > i || e.Upload.State == "done")
		})
		rig.advance(time.Hour)
	}
	waitFor(t, "gave up", 5*time.Second, func() bool { return rig.entry(a.Path).Upload.State == "done" })
	up := rig.entry(a.Path).Upload
	if up.Playlisted || !strings.Contains(up.Error, "playlist") {
		t.Fatalf("after giving up: %+v", up)
	}
	rig.g.mu.Lock()
	rig.g.abortAdds = 0
	videos := len(rig.g.videos)
	rig.g.mu.Unlock()
	_ = rig.e.uploads.Enqueue(a.Path, true)
	waitFor(t, "retried", 5*time.Second, func() bool { u := rig.entry(a.Path).Upload; return u.State == "done" && u.Playlisted && u.Error == "" })
	rig.g.mu.Lock()
	defer rig.g.mu.Unlock()
	if len(rig.g.videos) != videos {
		t.Fatal("uploaded the video a second time")
	}
}

// Uploaded before the Discord webhook was saved: "Post to Discord" posts it
// without uploading the video again.
func TestPostToDiscordLater(t *testing.T) {
	rig := newUploadRig(t, func(c *SharingConfig) { c.DiscordWebhook = "" })
	a := rig.addRecording(t, "a.mkv", 1000, RecordingEntry{Bracket: "3v3", Rated: true, Matchup: "RMP vs Cupid", Result: "loss"})
	_ = rig.e.uploads.Enqueue(a.Path, false)
	waitFor(t, "uploaded", 5*time.Second, func() bool { u := rig.entry(a.Path).Upload; return u != nil && u.State == "done" })
	if rig.entry(a.Path).Upload.Posted || len(rig.d.messages()) != 0 {
		t.Fatal("posted without a webhook")
	}
	// Asking again with no webhook does nothing.
	_ = rig.e.uploads.Enqueue(a.Path, true)
	if rig.entry(a.Path).Upload.State != "done" {
		t.Fatal("re-queued with nothing to do")
	}
	hook := rig.d.srv.URL + "/api/webhooks/1/x"
	rig.e.post(func() { rig.e.cfg.Sharing.DiscordWebhook = hook })
	waitFor(t, "webhook set", time.Second, func() bool { return rig.e.Config().Sharing.DiscordWebhook == hook })
	_ = rig.e.uploads.Enqueue(a.Path, true)
	waitFor(t, "posted", 5*time.Second, func() bool { u := rig.entry(a.Path).Upload; return u.State == "done" && u.Posted })
	rig.g.mu.Lock()
	videos := len(rig.g.videos)
	rig.g.mu.Unlock()
	if videos != 1 || len(rig.d.messages()) != 1 || !strings.Contains(rig.d.messages()[0], rig.entry(a.Path).Upload.URL) {
		t.Fatalf("videos %d, messages %v", videos, rig.d.messages())
	}
}
