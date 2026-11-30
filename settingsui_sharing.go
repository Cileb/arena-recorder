package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const oauthCallbackPath = "/oauth/callback"

func (ui *SettingsUI) redirectURI() string {
	return "http://" + ui.ln.Addr().String() + oauthCallbackPath
}

type sharedRecording struct {
	Path    string      `json:"path"`
	Name    string      `json:"name"`
	SavedAt time.Time   `json:"savedAt"`
	Bracket string      `json:"bracket"`
	Matchup string      `json:"matchup"`
	Result  string      `json:"result"`
	Size    string      `json:"size"`
	Upload  *UploadInfo `json:"upload"`
	Sent    int64       `json:"sent,omitempty"`
	Total   int64       `json:"total,omitempty"`
}

// GET /api/sharing: the YouTube account, the queue and recent recordings.
func (ui *SettingsUI) sharing(w http.ResponseWriter, r *http.Request) {
	e := ui.engine
	out := map[string]any{"available": e.YT != nil}
	if e.YT == nil {
		writeJSON(w, out)
		return
	}
	prog := e.uploads.Progress()
	entries := e.ledger.Entries()
	sort.Slice(entries, func(i, j int) bool { return entries[i].SavedAt.After(entries[j].SavedAt) })
	queued := 0
	var recent []sharedRecording
	for _, x := range entries {
		if x.Upload != nil && x.Upload.State == "queued" {
			queued++
		}
		if len(recent) >= 25 {
			continue
		}
		s := sharedRecording{Path: x.Path, Name: filepath.Base(x.Path), SavedAt: x.SavedAt, Bracket: x.Bracket,
			Matchup: x.Matchup, Result: x.Result, Size: formatGB(x.Size)}
		if x.Upload != nil {
			u := *x.Upload
			u.Session = "" // not the page's business
			s.Upload = &u
		}
		if prog.Path == x.Path {
			s.Sent, s.Total = prog.Sent, prog.Total
		}
		recent = append(recent, s)
	}
	out["account"] = e.YT.Account()
	out["redirectUri"] = ui.redirectURI()
	out["waiting"] = prog.Waiting
	out["queued"] = queued
	out["recordings"] = recent
	writeJSON(w, out)
}

// POST /api/youtube/connect {clientId, clientSecret}: saves them and returns
// the Google sign-in page, which is also opened in the browser.
func (ui *SettingsUI) youtubeConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || ui.engine.YT == nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		ClientID     string `json:"clientId"`
		ClientSecret string `json:"clientSecret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&q); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	q.ClientID, q.ClientSecret = strings.TrimSpace(q.ClientID), strings.TrimSpace(q.ClientSecret)
	if !strings.HasSuffix(q.ClientID, ".apps.googleusercontent.com") || q.ClientSecret == "" {
		writeJSON(w, map[string]any{"ok": false, "message": "Paste the client ID (it ends in .apps.googleusercontent.com) and the client secret first."})
		return
	}
	// Keep them in the settings, so the sign-in keeps working after a restart.
	cfg := ui.engine.Config()
	if cfg.Sharing.ClientID != q.ClientID || cfg.Sharing.ClientSecret != q.ClientSecret {
		cfg.Sharing.ClientID, cfg.Sharing.ClientSecret = q.ClientID, q.ClientSecret
		if err := ui.engine.ApplyConfig(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "message": "Couldn't save the settings: " + err.Error()})
			return
		}
	}
	u, err := ui.engine.YT.BeginAuth(ui.redirectURI())
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	opened := false
	if ui.OpenURL != nil {
		ui.OpenURL(u)
		opened = true
	}
	writeJSON(w, map[string]any{"ok": true, "url": u, "opened": opened})
}

func (ui *SettingsUI) youtubeDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || ui.engine.YT == nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ui.engine.YT.Disconnect(ctx)
	writeJSON(w, map[string]any{"ok": true})
}

// GET /oauth/callback: where Google sends the browser after sign-in.
func (ui *SettingsUI) oauthCallback(w http.ResponseWriter, r *http.Request) {
	if ui.engine.YT == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	msg, ok := "", false
	switch {
	case q.Get("error") == "access_denied":
		msg = "Sign-in was cancelled. You can try again from Arena Recorder's settings."
	case q.Get("error") != "":
		msg = "Google said: " + q.Get("error")
	default:
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		err := ui.engine.YT.FinishAuth(ctx, q.Get("state"), q.Get("code"))
		cancel()
		if err != nil {
			msg = err.Error() + "."
			if msg != "" {
				msg = strings.ToUpper(msg[:1]) + msg[1:]
			}
		} else {
			ok = true
			msg = "Connected to the YouTube channel " + ui.engine.YT.Account().Channel + "."
			ui.engine.log.Printf("Connected to YouTube (%s).", ui.engine.YT.Account().Channel)
			ui.engine.uploads.Wake()
		}
	}
	title := "Couldn't connect YouTube"
	if ok {
		title = "YouTube connected"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	_, _ = w.Write([]byte(`<!DOCTYPE html><meta charset="utf-8"><title>` + html.EscapeString(title) + `</title>
<style>body{font:15px/1.5 "Segoe UI",system-ui,sans-serif;display:grid;place-items:center;min-height:90vh;margin:0;background:#f6f7f9;color:#1d2330}
div{background:#fff;border:1px solid #dfe3ea;border-radius:10px;padding:28px 32px;max-width:440px}
h1{font-size:19px;margin:0 0 8px}@media(prefers-color-scheme:dark){body{background:#16181d;color:#e7e9ee}div{background:#1f2228;border-color:#343843}}</style>
<div><h1>` + html.EscapeString(title) + `</h1><p>` + html.EscapeString(msg) + `</p><p>You can close this tab and go back to Arena Recorder.</p></div>`))
}

// POST /api/upload {path, action: upload|cancel}
func (ui *SettingsUI) uploadAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || ui.engine.uploads == nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Path   string `json:"path"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&q); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var err error
	switch q.Action {
	case "upload":
		err = ui.engine.uploads.Enqueue(q.Path, true)
	case "cancel":
		err = ui.engine.uploads.Cancel(q.Path)
	default:
		err = errors.New("unknown action")
	}
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// POST /api/discord/test {webhook}
func (ui *SettingsUI) discordTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		Webhook string `json:"webhook"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&q); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	hook := strings.TrimSpace(q.Webhook)
	if !discordWebhookURL.MatchString(hook) && !(ui.allowTestWebhook != nil && ui.allowTestWebhook(hook)) {
		writeJSON(w, map[string]any{"ok": false, "message": "That isn't a Discord webhook link. It starts with https://discord.com/api/webhooks/."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := sendDiscord(ctx, &http.Client{Timeout: 15 * time.Second}, hook, "👋 Arena Recorder is connected. Match videos will be posted here."); err != nil {
		writeJSON(w, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
