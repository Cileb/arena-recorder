package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The YouTube side of sharing: signing in with the user's own Google Cloud
// OAuth client (a "Desktop app" client), and resumable uploads.

type YouTubeEndpoints struct {
	AuthURL, TokenURL, RevokeURL, APIBase, UploadBase string
}

var googleEndpoints = YouTubeEndpoints{
	AuthURL:    "https://accounts.google.com/o/oauth2/v2/auth",
	TokenURL:   "https://oauth2.googleapis.com/token",
	RevokeURL:  "https://oauth2.googleapis.com/revoke",
	APIBase:    "https://www.googleapis.com/youtube/v3",
	UploadBase: "https://www.googleapis.com/upload/youtube/v3",
}

// youtube.upload to upload; youtube to find, create and add to playlists.
const youtubeScopes = "https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube"

var errNotConnected = errors.New("YouTube isn't connected. Connect it under Sharing in Settings")

type ytToken struct {
	ClientID     string    `json:"clientId"`
	RefreshToken string    `json:"refreshToken"`
	AccessToken  string    `json:"accessToken"`
	Expiry       time.Time `json:"expiry"`
	Channel      string    `json:"channel"`
	ChannelID    string    `json:"channelId"`
}

type pendingAuth struct {
	verifier, redirect string
	created            time.Time
}

type YouTube struct {
	ep        YouTubeEndpoints
	client    *http.Client
	tokenPath string

	mu           sync.Mutex
	clientID     string
	clientSecret string
	tok          *ytToken
	pending      map[string]pendingAuth
	expired      bool // the sign-in stopped working and needs redoing
}

func NewYouTube(tokenPath string, ep YouTubeEndpoints) *YouTube {
	y := &YouTube{ep: ep, tokenPath: tokenPath, pending: map[string]pendingAuth{},
		client: &http.Client{Timeout: 0}}
	if data, err := os.ReadFile(tokenPath); err == nil {
		if plain, err := unprotectSecret(data); err == nil {
			var t ytToken
			if json.Unmarshal(plain, &t) == nil && t.RefreshToken != "" {
				y.tok = &t
			}
		}
	}
	return y
}

// SetClient sets the OAuth client from Settings. A sign-in made with a
// different client can't be refreshed with this one, so it's dropped.
func (y *YouTube) SetClient(id, secret string) {
	y.mu.Lock()
	defer y.mu.Unlock()
	id, secret = strings.TrimSpace(id), strings.TrimSpace(secret)
	y.clientID, y.clientSecret = id, secret
	if y.tok != nil && y.tok.ClientID != id {
		y.tok = nil
		_ = os.Remove(y.tokenPath)
	}
}

type YouTubeAccount struct {
	Configured bool   `json:"configured"` // client ID and secret entered
	Connected  bool   `json:"connected"`
	Channel    string `json:"channel"`
	Expired    bool   `json:"expired"`
}

func (y *YouTube) Account() YouTubeAccount {
	y.mu.Lock()
	defer y.mu.Unlock()
	a := YouTubeAccount{Configured: y.clientID != "" && y.clientSecret != "", Expired: y.expired}
	if y.tok != nil {
		a.Connected, a.Channel = true, y.tok.Channel
	}
	return a
}

func (y *YouTube) saveLocked() error {
	if y.tok == nil {
		_ = os.Remove(y.tokenPath)
		return nil
	}
	plain, _ := json.Marshal(y.tok)
	enc, err := protectSecret(plain)
	if err != nil {
		return err
	}
	tmp := y.tokenPath + ".tmp"
	if err := os.WriteFile(tmp, enc, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, y.tokenPath)
}

func randomURLSafe(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// BeginAuth returns the Google sign-in page to open. Google sends the browser
// back to redirect (a page of the settings server) with a code.
func (y *YouTube) BeginAuth(redirect string) (string, error) {
	y.mu.Lock()
	defer y.mu.Unlock()
	if y.clientID == "" || y.clientSecret == "" {
		return "", errors.New("enter the client ID and client secret first")
	}
	for s, p := range y.pending {
		if time.Since(p.created) > 15*time.Minute {
			delete(y.pending, s)
		}
	}
	state, verifier := randomURLSafe(24), randomURLSafe(48)
	y.pending[state] = pendingAuth{verifier: verifier, redirect: redirect, created: time.Now()}
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {y.clientID},
		"redirect_uri":          {redirect},
		"response_type":         {"code"},
		"scope":                 {youtubeScopes},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"access_type":           {"offline"},
		"prompt":                {"consent"},
	}
	return y.ep.AuthURL + "?" + q.Encode(), nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (y *YouTube) postToken(ctx context.Context, form url.Values) (tokenResponse, error) {
	var tr tokenResponse
	req, err := http.NewRequestWithContext(ctx, "POST", y.ep.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tr, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := y.client.Do(req)
	if err != nil {
		return tr, err
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr)
	if resp.StatusCode != 200 {
		if tr.Error == "" {
			tr.Error = resp.Status
		}
		return tr, fmt.Errorf("%s: %s", tr.Error, tr.Description)
	}
	return tr, nil
}

// FinishAuth trades the code from Google's redirect for a lasting sign-in.
func (y *YouTube) FinishAuth(ctx context.Context, state, code string) error {
	y.mu.Lock()
	p, ok := y.pending[state]
	delete(y.pending, state)
	id, secret := y.clientID, y.clientSecret
	y.mu.Unlock()
	if !ok {
		return errors.New("this sign-in link is old or wasn't started from Arena Recorder. Start again from Settings")
	}
	tr, err := y.postToken(ctx, url.Values{
		"client_id": {id}, "client_secret": {secret}, "code": {code},
		"code_verifier": {p.verifier}, "grant_type": {"authorization_code"}, "redirect_uri": {p.redirect},
	})
	if err != nil {
		return fmt.Errorf("Google didn't accept the sign-in (%v). Check the client ID and secret", err)
	}
	if tr.RefreshToken == "" {
		return errors.New("Google didn't give Arena Recorder lasting access. Try connecting again")
	}
	t := &ytToken{ClientID: id, RefreshToken: tr.RefreshToken, AccessToken: tr.AccessToken,
		Expiry: time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)}
	y.mu.Lock()
	y.tok, y.expired = t, false
	err = y.saveLocked()
	y.mu.Unlock()
	if err != nil {
		return err
	}
	// The channel name, so Settings can say which account is connected.
	var ch struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title string `json:"title"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := y.api(ctx, "GET", "/channels?part=snippet&mine=true", nil, &ch); err == nil && len(ch.Items) > 0 {
		y.mu.Lock()
		if y.tok != nil {
			y.tok.Channel, y.tok.ChannelID = ch.Items[0].Snippet.Title, ch.Items[0].ID
			_ = y.saveLocked()
		}
		y.mu.Unlock()
	} else if err == nil {
		return errors.New("that Google account doesn't have a YouTube channel yet. Create one on youtube.com, then connect again")
	}
	return nil
}

func (y *YouTube) Disconnect(ctx context.Context) {
	y.mu.Lock()
	tok := y.tok
	y.tok, y.expired = nil, false
	_ = y.saveLocked()
	y.mu.Unlock()
	if tok != nil {
		req, err := http.NewRequestWithContext(ctx, "POST", y.ep.RevokeURL, strings.NewReader(url.Values{"token": {tok.RefreshToken}}.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if resp, err := y.client.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}
}

func (y *YouTube) accessToken(ctx context.Context, force bool) (string, error) {
	y.mu.Lock()
	tok := y.tok
	id, secret := y.clientID, y.clientSecret
	if tok == nil {
		y.mu.Unlock()
		return "", errNotConnected
	}
	if !force && tok.AccessToken != "" && time.Until(tok.Expiry) > time.Minute {
		at := tok.AccessToken
		y.mu.Unlock()
		return at, nil
	}
	refresh := tok.RefreshToken
	y.mu.Unlock()

	tr, err := y.postToken(ctx, url.Values{"client_id": {id}, "client_secret": {secret},
		"refresh_token": {refresh}, "grant_type": {"refresh_token"}})
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid_grant") || strings.HasPrefix(err.Error(), "invalid_client") || strings.HasPrefix(err.Error(), "unauthorized_client") {
			y.mu.Lock()
			if y.tok == tok {
				y.tok, y.expired = nil, true
				_ = y.saveLocked()
			}
			y.mu.Unlock()
			return "", errors.New("the YouTube sign-in stopped working. Connect YouTube again under Sharing in Settings")
		}
		return "", err
	}
	y.mu.Lock()
	if y.tok == tok {
		tok.AccessToken = tr.AccessToken
		tok.Expiry = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		if tr.RefreshToken != "" {
			tok.RefreshToken = tr.RefreshToken
		}
		_ = y.saveLocked()
	}
	y.mu.Unlock()
	return tr.AccessToken, nil
}

// apiError is an error answer from YouTube.
type apiError struct {
	Status  int
	Reason  string
	Message string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("YouTube answered %d %s", e.Status, e.Reason)
}

// quota reports a daily limit; uploads wait for the next day.
func (e *apiError) quota() bool {
	switch e.Reason {
	case "quotaExceeded", "uploadLimitExceeded", "dailyLimitExceeded", "rateLimitExceeded", "userRateLimitExceeded":
		return true
	}
	return false
}

// retryable is a server-side hiccup worth trying again soon.
func (e *apiError) retryable() bool { return e.Status >= 500 || e.Status == 429 || e.Status == 408 }

func readAPIError(resp *http.Response) *apiError {
	var body struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	_ = json.Unmarshal(b, &body)
	e := &apiError{Status: resp.StatusCode, Message: body.Error.Message}
	if len(body.Error.Errors) > 0 {
		e.Reason = body.Error.Errors[0].Reason
	}
	return e
}

// send makes an authorised request, refreshing the sign-in once if YouTube says it has lapsed.
func (y *YouTube) send(ctx context.Context, build func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		at, err := y.accessToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+at)
		resp, err := y.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 401 && attempt == 0 {
			resp.Body.Close()
			continue
		}
		return resp, nil
	}
}

func (y *YouTube) api(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	resp, err := y.send(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, y.ep.APIBase+path, bytes.NewReader(body))
		if err == nil && in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return readAPIError(resp)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Uploads
// ---------------------------------------------------------------------------

type VideoMeta struct {
	Title       string
	Description string
	Privacy     string // unlisted, private or public
	Tags        []string
}

type ytVideo struct {
	ID     string `json:"id"`
	Status struct {
		Privacy         string `json:"privacyStatus"`
		UploadStatus    string `json:"uploadStatus"`
		RejectionReason string `json:"rejectionReason"`
		FailureReason   string `json:"failureReason"`
	} `json:"status"`
}

func videoContentType(path string) string {
	switch strings.ToLower(path[strings.LastIndex(path, ".")+1:]) {
	case "mp4", "m4v":
		return "video/mp4"
	case "mkv":
		return "video/x-matroska"
	case "mov":
		return "video/quicktime"
	case "flv":
		return "video/x-flv"
	case "ts":
		return "video/mp2t"
	}
	return "application/octet-stream"
}

// StartUpload opens a resumable upload session and returns its URL.
func (y *YouTube) StartUpload(ctx context.Context, m VideoMeta, size int64, contentType string) (string, error) {
	meta := map[string]any{
		"snippet": map[string]any{"title": m.Title, "description": m.Description, "tags": m.Tags, "categoryId": "20"},
		"status":  map[string]any{"privacyStatus": m.Privacy, "selfDeclaredMadeForKids": false},
	}
	body, _ := json.Marshal(meta)
	resp, err := y.send(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", y.ep.UploadBase+"/videos?uploadType=resumable&part=snippet,status", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
		req.Header.Set("X-Upload-Content-Type", contentType)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", readAPIError(resp)
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", errors.New("YouTube didn't start the upload")
	}
	return loc, nil
}

var errSessionGone = errors.New("upload session expired")

// finishResponse reads a chunk or status reply: 308 means "keep going" with
// the bytes received so far; 200/201 means done.
func finishResponse(resp *http.Response) (int64, *ytVideo, error) {
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 308:
		r := resp.Header.Get("Range") // "bytes=0-12345"
		if r == "" {
			return 0, nil, nil
		}
		if i := strings.LastIndex(r, "-"); i >= 0 {
			if n, err := strconv.ParseInt(r[i+1:], 10, 64); err == nil {
				return n + 1, nil, nil
			}
		}
		return 0, nil, fmt.Errorf("unexpected range %q", r)
	case resp.StatusCode == 200 || resp.StatusCode == 201:
		var v ytVideo
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil || v.ID == "" {
			return 0, nil, errors.New("YouTube finished the upload but didn't say which video it is")
		}
		return 0, &v, nil
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return 0, nil, errSessionGone
	default:
		return 0, nil, readAPIError(resp)
	}
}

// UploadOffset asks how much of an interrupted upload YouTube already has.
func (y *YouTube) UploadOffset(ctx context.Context, session string, size int64) (int64, *ytVideo, error) {
	resp, err := y.send(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, "PUT", session, nil)
		if err == nil {
			req.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			req.ContentLength = 0
		}
		return req, err
	})
	if err != nil {
		return 0, nil, err
	}
	return finishResponse(resp)
}

// UploadChunk sends data[start:start+n] of a size-byte file.
func (y *YouTube) UploadChunk(ctx context.Context, session string, chunk []byte, start, size int64, wrap func(io.Reader) io.Reader) (int64, *ytVideo, error) {
	resp, err := y.send(ctx, func() (*http.Request, error) {
		var body io.Reader = bytes.NewReader(chunk)
		if wrap != nil {
			body = wrap(body)
		}
		req, err := http.NewRequestWithContext(ctx, "PUT", session, body)
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(chunk))
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+int64(len(chunk))-1, size))
		return req, nil
	})
	if err != nil {
		return 0, nil, err
	}
	return finishResponse(resp)
}

// EnsurePlaylist finds the user's playlist with this title, or makes it.
func (y *YouTube) EnsurePlaylist(ctx context.Context, title, privacy string) (string, error) {
	page := ""
	for i := 0; i < 20; i++ {
		var list struct {
			Next  string `json:"nextPageToken"`
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title string `json:"title"`
				} `json:"snippet"`
			} `json:"items"`
		}
		path := "/playlists?part=snippet&mine=true&maxResults=50"
		if page != "" {
			path += "&pageToken=" + url.QueryEscape(page)
		}
		if err := y.api(ctx, "GET", path, nil, &list); err != nil {
			return "", err
		}
		for _, p := range list.Items {
			if strings.EqualFold(strings.TrimSpace(p.Snippet.Title), strings.TrimSpace(title)) {
				return p.ID, nil
			}
		}
		if list.Next == "" {
			break
		}
		page = list.Next
	}
	var made struct {
		ID string `json:"id"`
	}
	err := y.api(ctx, "POST", "/playlists?part=snippet,status", map[string]any{
		"snippet": map[string]any{"title": title, "description": "Arena matches recorded by Arena Recorder."},
		"status":  map[string]any{"privacyStatus": privacy},
	}, &made)
	return made.ID, err
}

func (y *YouTube) AddToPlaylist(ctx context.Context, playlistID, videoID string) error {
	return y.api(ctx, "POST", "/playlistItems?part=snippet", map[string]any{
		"snippet": map[string]any{"playlistId": playlistID, "resourceId": map[string]any{"kind": "youtube#video", "videoId": videoID}},
	}, nil)
}
