package main

import (
	"bufio"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestRealLog replays a real combat log through the parser and the engine's
// matchup logic (no OBS). Run with REAL_LOG=path.
func TestRealLog(t *testing.T) {
	path := os.Getenv("REAL_LOG")
	if path == "" {
		t.Skip("set REAL_LOG")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	e := NewEngine("", NewLogger(""))
	e.namer, _ = NewCompNamer(nil)
	var cur *Match
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	lastMe := ""
	for sc.Scan() {
		ev := ParseLine(sc.Text())
		if ev == nil {
			continue
		}
		switch ev.Type {
		case "me":
			if ev.GUID != lastMe {
				lastMe = ev.GUID
				e.myGUID = ev.GUID
			}
		case "combatant":
			e.handle(ev)
		case "start":
			if cur != nil && cur.InstanceID == ev.InstanceID && !cur.Ended {
				continue // next Shuffle round
			}
			if e.combatants == nil || e.combatantsDone {
				e.combatants = map[string]combatant{}
				e.combatantsDone = false
			}
			cur = &Match{InstanceID: ev.InstanceID, Bracket: ev.Bracket, Rated: ev.Rated, StartedAt: time.Now(), WinningTeam: -1}
			fmt.Printf("%s START %s\n", sc.Text()[:19], ev.Bracket)
		case "end":
			if cur == nil {
				continue
			}
			cur.Ended, cur.WinningTeam = true, ev.WinningTeam
			mu, res := e.describeMatch(*cur)
			cur.Matchup, cur.Result = mu, res
			e.combatantsDone = true
			fmt.Printf("%s END   %-22s %-6s players=%d me=%s  -> %s\n", sc.Text()[:19], mu, res, len(e.combatants), e.myGUID, RecordingName(*cur, ".mp4"))
			cur = nil
		}
	}
}
