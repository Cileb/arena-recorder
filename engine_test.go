package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthExample(t *testing.T) {
	got := OBSAuthString("supersecretpassword", "lM1GncleQOaCu9lT1yeUZhFYnqhsLLP1G5lAGo3ixaI=", "+IxH4CnCiqpX1rM9scsNynZzbOe4KhDeYcTNS3PDaeY=")
	if got != "1Ct943GAT+6YQUUX47Ia/ncufilbe6+oD6lY+5kaCu4=" {
		t.Fatalf("auth string mismatch: %s", got)
	}
}

func TestParseLine(t *testing.T) {
	ev := ParseLine("11/28/2026 16:45:00.1234-5  ARENA_MATCH_START,2547,33,3v3,1")
	if ev == nil || ev.Type != "start" || ev.InstanceID != "2547" || ev.Bracket != "3v3" || !ev.Rated {
		t.Fatalf("start: %+v", ev)
	}
	ev = ParseLine("11/28 16:45:00.123  ARENA_MATCH_START,1505,33,Rated Solo Shuffle,0")
	if ev.Bracket != "Rated Solo Shuffle" || !ev.Rated {
		t.Fatalf("shuffle should be rated: %+v", ev)
	}
	ev = ParseLine("11/28 16:45:00.123  ARENA_MATCH_START,1505,33,Skirmish,0")
	if ev.Rated {
		t.Fatalf("skirmish should be unrated: %+v", ev)
	}
	ev = ParseLine("11/28/2026 16:48:12.456-5  ARENA_MATCH_END,1,192,2310,2301")
	if ev.Type != "end" || ev.DurationSec != 192 {
		t.Fatalf("end: %+v", ev)
	}
	ev = ParseLine(`11/28/2026 16:48:20.000-5  ZONE_CHANGE,1,"Eastern Kingdoms, North",0`)
	if ev.Type != "zone" || ev.InstanceID != "1" || ev.ZoneName != "Eastern Kingdoms, North" {
		t.Fatalf("zone: %+v", ev)
	}
	if ParseLine(`11/28/2026 16:45:00.1  SPELL_DAMAGE,Player-1,"x"`) != nil {
		t.Fatal("should ignore other events")
	}
}

func TestRecordingName(t *testing.T) {
	m := Match{Bracket: "Rated Solo Shuffle", Rated: true, StartedAt: time.Date(2026, 11, 28, 16, 45, 0, 0, time.Local)}
	if got := RecordingName(m, ".mkv"); got != "2026-11-28_16-45-00_Rated-Solo-Shuffle.mkv" {
		t.Fatal(got)
	}
	m = Match{Bracket: "3v3", Rated: true, StartedAt: m.StartedAt, Matchup: "RMP vs Cupid", Result: "win"}
	if got := RecordingName(m, ".mp4"); got != "2026-11-28_16-45-00_3v3_RMP vs Cupid_win.mp4" {
		t.Fatal(got)
	}
	m.Matchup = `Weird/Name? vs "X"`
	if got := RecordingName(m, ".mp4"); got != `2026-11-28_16-45-00_3v3_Weird-Name- vs -X-_win.mp4` {
		t.Fatal(got)
	}
}

// ---------------------------------------------------------------------------
// Mock OBS
// ---------------------------------------------------------------------------

type mockOBS struct {
	mu        sync.Mutex
	password  string
	videos    string
	recording bool
	starts    int
	stops     int
	file      string
	n         int
	conns     int
	ln        net.Listener
	// extra handles requests the basic mock doesn't. ok=false means "not handled";
	// a non-empty fail makes the request fail with that comment.
	extra func(reqType string, data json.RawMessage) (resp map[string]any, fail string, ok bool)
}

func newMockOBS(t *testing.T, password, videos string) *mockOBS {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mockOBS{password: password, videos: videos, ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mockOBS) port() int { return m.ln.Addr().(*net.TCPAddr).Port }

func (m *mockOBS) get(f func() int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return f()
}

func (m *mockOBS) isRecording() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recording
}

func (m *mockOBS) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	key := req.Header.Get("Sec-WebSocket-Key")
	fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", wsAcceptKey(key))
	m.mu.Lock()
	m.conns++
	m.mu.Unlock()
	salt, challenge := "c2FsdA==", "Y2hhbGxlbmdl"
	send := func(v any) {
		b, _ := json.Marshal(v)
		_ = wsWriteFrame(c, opText, b, false)
	}
	send(map[string]any{"op": 0, "d": map[string]any{"rpcVersion": 1, "authentication": map[string]string{"salt": salt, "challenge": challenge}}})
	for {
		op, _, payload, err := wsReadFrame(br)
		if err != nil || op == opClose {
			return
		}
		var msg struct {
			Op int `json:"op"`
			D  struct {
				Authentication string          `json:"authentication"`
				RequestType    string          `json:"requestType"`
				RequestID      string          `json:"requestId"`
				RequestData    json.RawMessage `json:"requestData"`
			} `json:"d"`
		}
		_ = json.Unmarshal(payload, &msg)
		switch msg.Op {
		case 1:
			m.mu.Lock()
			pw := m.password
			m.mu.Unlock()
			if msg.D.Authentication != OBSAuthString(pw, salt, challenge) {
				_ = wsWriteFrame(c, opClose, []byte{0x0f, 0xa9}, false) // 4009
				return
			}
			send(map[string]any{"op": 2, "d": map[string]any{"negotiatedRpcVersion": 1}})
		case 6:
			m.mu.Lock()
			extra := m.extra
			m.mu.Unlock()
			if extra != nil {
				if resp, fail, ok := extra(msg.D.RequestType, msg.D.RequestData); ok {
					status := map[string]any{"result": fail == "", "code": 100}
					if fail != "" {
						status["code"] = 601
						status["comment"] = fail
					}
					if resp == nil {
						resp = map[string]any{}
					}
					send(map[string]any{"op": 7, "d": map[string]any{
						"requestType": msg.D.RequestType, "requestId": msg.D.RequestID,
						"requestStatus": status, "responseData": resp,
					}})
					continue
				}
			}
			data := map[string]any{}
			m.mu.Lock()
			switch msg.D.RequestType {
			case "GetRecordStatus":
				data["outputActive"] = m.recording
			case "GetRecordDirectory":
				data["recordDirectory"] = m.videos
			case "StartRecord":
				m.recording = true
				m.starts++
				m.n++
				m.file = filepath.Join(m.videos, fmt.Sprintf("obs-%d.mkv", m.n))
				_ = os.WriteFile(m.file, []byte("video"), 0o644)
			case "StopRecord":
				m.recording = false
				m.stops++
				data["outputPath"] = m.file
			}
			m.mu.Unlock()
			send(map[string]any{"op": 7, "d": map[string]any{
				"requestType": msg.D.RequestType, "requestId": msg.D.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100}, "responseData": data,
			}})
		}
	}
}

// ---------------------------------------------------------------------------
// End-to-end scenarios
// ---------------------------------------------------------------------------

const ts = "11/28/2026 16:45:00.1234-5  "

// combatantLine builds a COMBATANT_INFO line in the format WoW writes today
// (22 stats, then the spec, then the talent list).
func combatantLine(guid string, team, spec int) string {
	return fmt.Sprintf("COMBATANT_INFO,%s,%d,330,504,52760,4396,0,0,0,0,0,0,0,98,0,1483,1483,1483,0,0,1741,1741,1741,1031,%d,[(62084,80140,1),(62088,80144,1)],(0,0,0,0),[],[(1,2,3)],[],1,42,2300,0", guid, team, spec)
}

func appendLine(t *testing.T, file, s string) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.WriteString(ts + s + "\r\n")
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func TestEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	videos := filepath.Join(tmp, "videos")
	logs := filepath.Join(tmp, "Logs")
	_ = os.MkdirAll(videos, 0o755)
	_ = os.MkdirAll(logs, 0o755)
	obs := newMockOBS(t, "hunter2", videos)

	logFile := filepath.Join(logs, "WoWCombatLog-112826_164000.txt")
	appendLine(t, logFile, "ARENA_MATCH_START,9999,33,3v3,1") // old match: must be ignored

	cfg := DefaultConfig()
	cfg.WowLogsFolder = logs
	cfg.OBS = OBSConfig{Host: "127.0.0.1", Port: obs.port(), Password: "wrong"}
	cfg.StopDelaySeconds = 1
	cfg.PollIntervalMs = 100
	configPath := filepath.Join(tmp, "config.json")
	if err := SaveConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}

	var nmu sync.Mutex
	var notes []string
	e := NewEngine(configPath, NewLogger(filepath.Join(tmp, "recorder.log")))
	e.Notify = func(title, body string) {
		nmu.Lock()
		notes = append(notes, title+": "+body)
		nmu.Unlock()
	}
	e.Start()

	// Wrong password -> BadPassword state
	waitFor(t, "bad password state", 3*time.Second, func() bool { return e.Snapshot().OBS == OBSBadPassword })

	// Fix the password in config.json -> reload -> connected
	time.Sleep(1100 * time.Millisecond) // make sure the file's mod time changes
	cfg.OBS.Password = "hunter2"
	_ = SaveConfig(configPath, cfg)
	waitFor(t, "connected after config reload", 6*time.Second, func() bool { return e.Snapshot().OBS == OBSConnected })
	if obs.get(func() int { return obs.starts }) != 0 {
		t.Fatal("old match in the log should not start a recording")
	}

	// 3v3: RMP (us, team 1) vs Cupid. Player info lines follow the start line,
	// and the log marks our own character with the "mine" flag (0x511).
	appendLine(t, logFile, "ARENA_MATCH_START,2547,33,3v3,1")
	appendLine(t, logFile, combatantLine("Player-1-AAA", 1, 63))  // Fire Mage (me)
	appendLine(t, logFile, combatantLine("Player-1-BBB", 1, 261)) // Sub Rogue
	appendLine(t, logFile, combatantLine("Player-1-CCC", 1, 257)) // Holy Priest
	appendLine(t, logFile, combatantLine("Player-2-DDD", 0, 253)) // BM Hunter
	appendLine(t, logFile, combatantLine("Player-2-EEE", 0, 70))  // Ret
	appendLine(t, logFile, combatantLine("Player-2-FFF", 0, 256)) // Disc
	appendLine(t, logFile, `SPELL_CAST_SUCCESS,Player-1-AAA,"Cileb-Crushridge",0x511,0x0,0000000000000000,nil,0x80000000,0x80000000,133,"Fireball",0x4`)
	waitFor(t, "3v3 recording", 2*time.Second, obs.isRecording)
	if s := e.Snapshot(); !s.Recording || s.Match.Bracket != "3v3" {
		t.Fatalf("status: %+v", s)
	}
	appendLine(t, logFile, "ARENA_MATCH_END,1,192,2310,2301")
	time.Sleep(500 * time.Millisecond)
	if !obs.isRecording() {
		t.Fatal("should keep recording during the stop delay")
	}
	waitFor(t, "3v3 stop", 3*time.Second, func() bool { return !obs.isRecording() })
	waitFor(t, "3v3 renamed with matchup", 3*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(videos, "*_3v3_RMP vs Cupid_win.mkv"))
		return len(files) == 1
	})

	// Solo Shuffle, as WoW logs it: one start and one end for all six rounds.
	// The rated flag isn't set for Shuffle, but it still counts as rated.
	appendLine(t, logFile, "ARENA_MATCH_START,1505,33,Rated Solo Shuffle,0")
	waitFor(t, "shuffle recording", 2*time.Second, obs.isRecording)
	time.Sleep(1500 * time.Millisecond)
	if !obs.isRecording() || obs.get(func() int { return obs.starts }) != 2 {
		t.Fatal("shuffle should be one continuous recording")
	}
	appendLine(t, logFile, "ARENA_MATCH_END,1,201,0,0")
	time.Sleep(500 * time.Millisecond)
	if !obs.isRecording() {
		t.Fatal("should keep recording during the stop delay")
	}
	waitFor(t, "shuffle stops after the normal delay", 2*time.Second, func() bool { return !obs.isRecording() })
	waitFor(t, "shuffle named without matchup", 3*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(videos, "*_Rated-Solo-Shuffle.mkv"))
		return len(files) == 1
	})

	// Regression: a new match while a delayed stop is pending must not be cut short.
	appendLine(t, logFile, "ARENA_MATCH_START,100,33,3v3,1")
	waitFor(t, "match A", 2*time.Second, obs.isRecording)
	appendLine(t, logFile, "ARENA_MATCH_END,1,50,0,0")
	time.Sleep(300 * time.Millisecond)
	appendLine(t, logFile, "ARENA_MATCH_START,200,33,3v3,1")
	waitFor(t, "match B started", 2*time.Second, func() bool { return obs.get(func() int { return obs.starts }) == 4 })
	time.Sleep(1500 * time.Millisecond) // past match A's stop delay
	if !obs.isRecording() {
		t.Fatal("match B recording was cut short by match A's stop timer")
	}
	appendLine(t, logFile, "ARENA_MATCH_END,1,60,0,0")
	waitFor(t, "match B stop", 3*time.Second, func() bool { return !obs.isRecording() })

	// Leaving early
	appendLine(t, logFile, "ARENA_MATCH_START,980,33,2v2,0")
	waitFor(t, "2v2 recording", 2*time.Second, obs.isRecording)
	appendLine(t, logFile, `ZONE_CHANGE,980,"Nagrand Arena",0`)
	time.Sleep(400 * time.Millisecond)
	if !obs.isRecording() {
		t.Fatal("same-zone change should not stop")
	}
	appendLine(t, logFile, `ZONE_CHANGE,2552,"Khaz Algar",0`)
	waitFor(t, "leave stops", 2*time.Second, func() bool { return !obs.isRecording() })

	// Manual recording left alone
	obs.mu.Lock()
	obs.recording = true
	before := obs.starts
	obs.mu.Unlock()
	appendLine(t, logFile, "ARENA_MATCH_START,2547,33,3v3,1")
	time.Sleep(500 * time.Millisecond)
	appendLine(t, logFile, "ARENA_MATCH_END,1,100,0,0")
	time.Sleep(1700 * time.Millisecond)
	if obs.get(func() int { return obs.starts }) != before || !obs.isRecording() {
		t.Fatal("manual recording should be untouched")
	}
	obs.mu.Lock()
	obs.recording = false
	obs.mu.Unlock()

	// Paused
	e.SetPaused(true)
	time.Sleep(100 * time.Millisecond)
	appendLine(t, logFile, "ARENA_MATCH_START,2547,33,3v3,1")
	time.Sleep(500 * time.Millisecond)
	if obs.isRecording() {
		t.Fatal("paused should not record")
	}
	appendLine(t, logFile, "ARENA_MATCH_END,1,100,0,0")
	e.SetPaused(false)

	// New combat log file (a fresh /combatlog) is read from the start
	time.Sleep(200 * time.Millisecond)
	file2 := filepath.Join(logs, "WoWCombatLog-112826_190000.txt")
	appendLine(t, file2, "ARENA_MATCH_START,2547,33,3v3,1")
	waitFor(t, "new log file picked up", 2*time.Second, obs.isRecording)

	if got := e.RecordingFolder(); got != videos {
		t.Fatalf("recording folder: %q", got)
	}

	// Quitting mid-match stops the recording
	e.Shutdown()
	if obs.isRecording() {
		t.Fatal("shutdown should stop the recording")
	}

	files, _ := filepath.Glob(filepath.Join(videos, "*"))
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	t.Logf("recordings: %s", strings.Join(names, ", "))
	nmu.Lock()
	t.Logf("notifications: %q", notes)
	nmu.Unlock()
}

func TestNeedsPassword(t *testing.T) {
	tmp := t.TempDir()
	obs := newMockOBS(t, "secret", tmp)
	var mu sync.Mutex
	var last OBSState
	c := NewOBSClient(OBSConfig{Host: "127.0.0.1", Port: obs.port()}, NewLogger(""), func(s OBSState) {
		mu.Lock()
		last = s
		mu.Unlock()
	})
	go c.Run()
	defer c.Stop()
	waitFor(t, "needs password", 3*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return last == OBSNeedsPassword })
}

func TestUnreachable(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	c := NewOBSClient(OBSConfig{Host: "127.0.0.1", Port: port}, NewLogger(""), nil)
	go c.Run()
	defer c.Stop()
	waitFor(t, "unreachable", 5*time.Second, func() bool { return c.State() == OBSUnreachable })
}
