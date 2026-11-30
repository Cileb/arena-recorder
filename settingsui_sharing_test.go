package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newSharingUI(t *testing.T) (*Engine, *SettingsUI, *fakeGoogle) {
	t.Helper()
	g := newFakeGoogle(t)
	tmp := t.TempDir()
	cfg := DefaultConfig()
	cfg.WowLogsFolder = tmp
	cfg.ManageOBS = false
	configPath := filepath.Join(tmp, "config.json")
	_ = SaveConfig(configPath, cfg)
	e := NewEngine(configPath, NewLogger(""))
	e.OBSWebSocketPath = ""
	e.YouTubeEndpoints = g.endpoints()
	e.Start()
	t.Cleanup(e.Shutdown)
	ui, err := NewSettingsUI(e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ui.Close)
	return e, ui, g
}

func TestSharingSettings(t *testing.T) {
	e, ui, g := newSharingUI(t)

	_, r := call(t, ui, "GET", "/api/sharing", nil, nil)
	if r["available"] != true || r["account"].(map[string]any)["connected"] != false {
		t.Fatalf("sharing: %v", r)
	}

	// Connect: needs the client details first.
	_, r = call(t, ui, "POST", "/api/youtube/connect", map[string]any{"clientId": "nope", "clientSecret": ""}, nil)
	if r["ok"] != false {
		t.Fatal("connected without a client")
	}
	var opened string
	ui.OpenURL = func(u string) { opened = u }
	_, r = call(t, ui, "POST", "/api/youtube/connect", map[string]any{"clientId": "id.apps.googleusercontent.com", "clientSecret": "secret"}, nil)
	if r["ok"] != true || r["opened"] != true || opened != r["url"] {
		t.Fatalf("connect: %v", r)
	}
	if c := e.Config().Sharing; c.ClientID != "id.apps.googleusercontent.com" || c.ClientSecret != "secret" {
		t.Fatalf("client not saved: %+v", c)
	}
	authURL, _ := url.Parse(opened)
	q := authURL.Query()
	if q.Get("redirect_uri") != ui.redirectURI() {
		t.Fatalf("redirect: %s", q.Get("redirect_uri"))
	}
	g.mu.Lock()
	g.challenge = q.Get("code_challenge")
	g.mu.Unlock()

	// Google sends the browser back, without the page token. A wrong state is refused...
	get := func(path string) (int, string) {
		u, _ := url.Parse(ui.URL())
		resp, err := http.Get("http://" + u.Host + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if _, body := get(oauthCallbackPath + "?state=forged&code=good-code"); !strings.Contains(body, "connect YouTube</title>") || !strings.Contains(body, "This sign-in link is old") {
		t.Fatalf("forged state: %s", body)
	}
	if e.YT.Account().Connected {
		t.Fatal("connected from a forged redirect")
	}
	// ...the token exemption is only for that one page...
	if code, _ := get("/api/sharing"); code != 403 {
		t.Fatalf("API without token: %d", code)
	}
	// ...and the real redirect connects.
	if _, body := get(oauthCallbackPath + "?state=" + url.QueryEscape(q.Get("state")) + "&code=good-code"); !strings.Contains(body, "Connected to the YouTube channel Cileb") {
		t.Fatalf("callback: %s", body)
	}
	_, r = call(t, ui, "GET", "/api/sharing", nil, nil)
	if acc := r["account"].(map[string]any); acc["connected"] != true || acc["channel"] != "Cileb" {
		t.Fatalf("after connect: %v", r)
	}
	// Cancelled sign-in.
	if _, body := get(oauthCallbackPath + "?error=access_denied"); !strings.Contains(body, "cancelled") {
		t.Fatalf("cancel page: %s", body)
	}

	// Recent recordings, uploading one by hand.
	vid := filepath.Join(t.TempDir(), "2026-11-28_19-45-02_3v3_RMP vs Cupid_win.mkv")
	_ = os.WriteFile(vid, []byte("some video"), 0o644)
	e.ledger.Add(RecordingEntry{Path: vid, SavedAt: time.Now(), Bracket: "3v3", Rated: true, Matchup: "RMP vs Cupid", Result: "win", Size: 10})
	_, r = call(t, ui, "GET", "/api/sharing", nil, nil)
	recs := r["recordings"].([]any)
	if len(recs) != 1 || recs[0].(map[string]any)["upload"] != nil {
		t.Fatalf("recordings: %v", recs)
	}
	_, r = call(t, ui, "POST", "/api/upload", map[string]any{"path": vid, "action": "upload"}, nil)
	if r["ok"] != true {
		t.Fatalf("upload: %v", r)
	}
	waitFor(t, "uploaded from settings", 5*time.Second, func() bool {
		_, r := call(t, ui, "GET", "/api/sharing", nil, nil)
		u, _ := r["recordings"].([]any)[0].(map[string]any)["upload"].(map[string]any)
		return u != nil && u["state"] == "done" && strings.HasPrefix(u["url"].(string), "https://youtu.be/")
	})
	// Not a recording Arena Recorder knows: refused.
	_, r = call(t, ui, "POST", "/api/upload", map[string]any{"path": "C:/Windows/notepad.exe", "action": "upload"}, nil)
	if r["ok"] != false {
		t.Fatal("uploaded an unknown file")
	}

	// Discord test message.
	d := newFakeDiscord(t)
	_, r = call(t, ui, "POST", "/api/discord/test", map[string]any{"webhook": d.srv.URL + "/api/webhooks/1/x"}, nil)
	if r["ok"] != false {
		t.Fatal("posted to a non-Discord address")
	}
	ui.allowTestWebhook = func(s string) bool { return strings.HasPrefix(s, d.srv.URL) }
	_, r = call(t, ui, "POST", "/api/discord/test", map[string]any{"webhook": d.srv.URL + "/api/webhooks/1/x"}, nil)
	if r["ok"] != true || len(d.messages()) != 1 {
		t.Fatalf("discord test: %v %v", r, d.messages())
	}

	// Validation.
	_, r = call(t, ui, "GET", "/api/settings", nil, nil)
	cfg := r["config"].(map[string]any)
	sh := cfg["sharing"].(map[string]any)
	sh["privacy"] = "friends"
	sh["discordWebhook"] = "https://example.com/hook"
	sh["clientId"] = "abc"
	_, r = call(t, ui, "POST", "/api/settings", map[string]any{"config": cfg}, nil)
	errs, _ := r["errors"].(map[string]any)
	for _, k := range []string{"sharing.privacy", "sharing.discordWebhook", "sharing.clientId"} {
		if errs[k] == nil {
			t.Errorf("no error for %s: %v", k, errs)
		}
	}

	// Disconnect.
	_, r = call(t, ui, "POST", "/api/youtube/disconnect", map[string]any{}, nil)
	if r["ok"] != true || e.YT.Account().Connected {
		t.Fatal("not disconnected")
	}
}
