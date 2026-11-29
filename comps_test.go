package main

import "testing"

func team(ids ...int) []Spec {
	var out []Spec
	for _, id := range ids {
		out = append(out, specs[id])
	}
	return out
}

func TestCompNames(t *testing.T) {
	n, warn := NewCompNamer(nil)
	if len(warn) != 0 {
		t.Fatal(warn)
	}
	cases := []struct {
		team []Spec
		want string
	}{
		{team(261, 63, 256), "RMP"},               // Sub, Fire, Disc
		{team(259, 64, 257), "RMP"},               // Assa, Frost Mage, Holy Priest
		{team(253, 70, 256), "Cupid"},             // BM, Ret, Disc
		{team(254, 103, 65), "Jungle"},            // MM, Feral, HPal
		{team(261, 254, 257), "Thug"},             // Sub, MM, Holy Priest
		{team(71, 252, 65), "TSG"},                // Arms, Unholy, HPal
		{team(261, 265, 264), "RLS"},              // Sub, Affli, Resto Sham
		{team(261, 258, 264), "RPS"},              // Sub, Shadow, Resto Sham (not Shadowplay: no warlock)
		{team(265, 258, 105), "Shadowplay"},       // Affli, Shadow, RDruid
		{team(265, 262, 105), "LSD"},              // more specific than Shadowplay/others
		{team(261, 63, 105), "Mage Rogue RDruid"}, // no name by default
		{team(577, 254, 256), "DH Hunter Disc"},   // unnamed: DPS sorted, healer last
		{team(259, 256), "Rogue Disc"},            // 2v2
		{team(63, 261), "Mage Rogue"},             // double DPS 2v2
	}
	for _, c := range cases {
		if got := n.Name(c.team); got != c.want {
			t.Errorf("%v: got %q, want %q", c.team, got, c.want)
		}
	}
}

func TestUserCompNames(t *testing.T) {
	n, warn := NewCompNamer(map[string]string{
		"RMD":     "Rogue + Mage + Druid healer",
		"RMP":     "Rogue + Frost Mage + Discipline Priest", // narrower override
		"Bad":     "Rogue + Wizard",
		"BadSpec": "Holy Mage + Rogue",
	})
	if len(warn) != 2 {
		t.Fatalf("want 2 warnings, got %v", warn)
	}
	if got := n.Name(team(261, 63, 105)); got != "RMD" {
		t.Errorf("RMD: %q", got)
	}
	if got := n.Name(team(261, 64, 256)); got != "RMP" {
		t.Errorf("override RMP: %q", got)
	}
	// The user's narrower RMP replaces the default one, so Fire/Holy Priest isn't RMP any more.
	if got := n.Name(team(261, 63, 257)); got != "Mage Rogue HPriest" {
		t.Errorf("after override: %q", got)
	}
}

func TestParseSlotAliases(t *testing.T) {
	for _, s := range []string{"Ret Pally", "feral druid", "Resto Shaman", "DK", "dh", "Shadow Priest", "MW Monk", "Pres Evoker", "Priest healer", "any healer", "Devourer Demon Hunter"} {
		if _, err := parseSlot(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	sl, _ := parseSlot("Resto Shaman")
	if sl.healer != 1 || sl.spec != "Restoration" || sl.class != "Shaman" {
		t.Errorf("resto shaman slot: %+v", sl)
	}
}

func TestParseCombatantAndMe(t *testing.T) {
	ev := ParseLine(ts + combatantLine("Player-60-0ABC", 1, 1480))
	if ev == nil || ev.Type != "combatant" || ev.Team != 1 || ev.SpecID != 1480 || ev.GUID != "Player-60-0ABC" {
		t.Fatalf("%+v", ev)
	}
	ev = ParseLine(ts + `SPELL_DAMAGE,Player-60-0ABC,"Me-Realm",0x511,0x0,Player-61-0DEF,"Them-Realm",0x548,0x0,133,"Fireball",0x4`)
	if ev == nil || ev.Type != "me" || ev.GUID != "Player-60-0ABC" {
		t.Fatalf("me: %+v", ev)
	}
	if ev := ParseLine(ts + `SPELL_DAMAGE,Player-61-0DEF,"Them-Realm",0x548,0x0,Player-60-0ABC,"Me-Realm",0x511,0x0,133,"x",0x4`); ev != nil {
		t.Fatalf("enemy source must not be me: %+v", ev)
	}
	if ev := ParseLine(ts + `SPELL_DAMAGE,Pet-0-1,"Pet",0x1111,0x0,Player-61-0DEF,"x",0x548,0x0,1,"x",0x1`); ev != nil {
		t.Fatalf("pet must not be me: %+v", ev)
	}
	ev = ParseLine(ts + "ARENA_MATCH_START,1505,0,Skirmish,0")
	if ev.Rated {
		t.Fatalf("skirmish: %+v", ev)
	}
	ev = ParseLine(ts + "ARENA_MATCH_END,0,58,0,0")
	if ev.WinningTeam != 0 || ev.DurationSec != 58 {
		t.Fatalf("end: %+v", ev)
	}
}
