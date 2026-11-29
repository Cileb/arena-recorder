package main

import (
	"fmt"
	"sort"
	"strings"
)

// ---------------------------------------------------------------------------
// Specs
// ---------------------------------------------------------------------------

type Spec struct {
	ID     int
	Class  string // "Rogue", "Death Knight", ...
	Name   string // "Subtlety", "Discipline", ...
	Healer bool
	Short  string // short label used when a comp has no name
}

var specs = map[int]Spec{}

func addSpec(id int, class, name string, healer bool, short string) {
	specs[id] = Spec{ID: id, Class: class, Name: name, Healer: healer, Short: short}
}

func init() {
	addSpec(250, "Death Knight", "Blood", false, "DK")
	addSpec(251, "Death Knight", "Frost", false, "DK")
	addSpec(252, "Death Knight", "Unholy", false, "DK")
	addSpec(577, "Demon Hunter", "Havoc", false, "DH")
	addSpec(581, "Demon Hunter", "Vengeance", false, "DH")
	addSpec(1480, "Demon Hunter", "Devourer", false, "DH")
	addSpec(102, "Druid", "Balance", false, "Boomkin")
	addSpec(103, "Druid", "Feral", false, "Feral")
	addSpec(104, "Druid", "Guardian", false, "Bear")
	addSpec(105, "Druid", "Restoration", true, "RDruid")
	addSpec(1467, "Evoker", "Devastation", false, "Dev")
	addSpec(1468, "Evoker", "Preservation", true, "Pres")
	addSpec(1473, "Evoker", "Augmentation", false, "Aug")
	addSpec(253, "Hunter", "Beast Mastery", false, "Hunter")
	addSpec(254, "Hunter", "Marksmanship", false, "Hunter")
	addSpec(255, "Hunter", "Survival", false, "Hunter")
	addSpec(62, "Mage", "Arcane", false, "Mage")
	addSpec(63, "Mage", "Fire", false, "Mage")
	addSpec(64, "Mage", "Frost", false, "Mage")
	addSpec(268, "Monk", "Brewmaster", false, "Brew")
	addSpec(269, "Monk", "Windwalker", false, "WW")
	addSpec(270, "Monk", "Mistweaver", true, "MW")
	addSpec(65, "Paladin", "Holy", true, "HPal")
	addSpec(66, "Paladin", "Protection", false, "Pally")
	addSpec(70, "Paladin", "Retribution", false, "Ret")
	addSpec(256, "Priest", "Discipline", true, "Disc")
	addSpec(257, "Priest", "Holy", true, "HPriest")
	addSpec(258, "Priest", "Shadow", false, "SPriest")
	addSpec(259, "Rogue", "Assassination", false, "Rogue")
	addSpec(260, "Rogue", "Outlaw", false, "Rogue")
	addSpec(261, "Rogue", "Subtlety", false, "Rogue")
	addSpec(262, "Shaman", "Elemental", false, "Ele")
	addSpec(263, "Shaman", "Enhancement", false, "Enh")
	addSpec(264, "Shaman", "Restoration", true, "RSham")
	addSpec(265, "Warlock", "Affliction", false, "Lock")
	addSpec(266, "Warlock", "Demonology", false, "Lock")
	addSpec(267, "Warlock", "Destruction", false, "Lock")
	addSpec(71, "Warrior", "Arms", false, "Warrior")
	addSpec(72, "Warrior", "Fury", false, "Warrior")
	addSpec(73, "Warrior", "Protection", false, "Warrior")
}

// ---------------------------------------------------------------------------
// Comp rules: "Rogue + Mage + Priest healer"
// ---------------------------------------------------------------------------

var classAliases = map[string]string{
	"death knight": "Death Knight", "dk": "Death Knight",
	"demon hunter": "Demon Hunter", "dh": "Demon Hunter",
	"druid": "Druid", "evoker": "Evoker", "hunter": "Hunter", "mage": "Mage", "monk": "Monk",
	"paladin": "Paladin", "pally": "Paladin", "pal": "Paladin",
	"priest": "Priest", "rogue": "Rogue",
	"shaman": "Shaman", "sham": "Shaman", "shammy": "Shaman",
	"warlock": "Warlock", "lock": "Warlock", "warrior": "Warrior", "war": "Warrior",
}

var specAliases = map[string]string{
	"ret": "Retribution", "retribution": "Retribution", "feral": "Feral", "balance": "Balance", "boomkin": "Balance",
	"ele": "Elemental", "elemental": "Elemental", "enh": "Enhancement", "enhance": "Enhancement", "enhancement": "Enhancement",
	"shadow": "Shadow", "ww": "Windwalker", "windwalker": "Windwalker", "havoc": "Havoc", "devourer": "Devourer",
	"dev": "Devastation", "devastation": "Devastation", "aug": "Augmentation", "augmentation": "Augmentation",
	"arms": "Arms", "fury": "Fury", "unholy": "Unholy", "frost": "Frost", "blood": "Blood", "fire": "Fire", "arcane": "Arcane",
	"assassination": "Assassination", "assa": "Assassination", "outlaw": "Outlaw", "sub": "Subtlety", "subtlety": "Subtlety",
	"bm": "Beast Mastery", "beast mastery": "Beast Mastery", "mm": "Marksmanship", "marksmanship": "Marksmanship",
	"survival": "Survival", "sv": "Survival", "affliction": "Affliction", "affli": "Affliction", "demonology": "Demonology",
	"demo": "Demonology", "destruction": "Destruction", "destro": "Destruction", "disc": "Discipline", "discipline": "Discipline",
	"holy": "Holy", "resto": "Restoration", "restoration": "Restoration", "mw": "Mistweaver", "mistweaver": "Mistweaver",
	"pres": "Preservation", "preservation": "Preservation", "brewmaster": "Brewmaster", "guardian": "Guardian",
	"protection": "Protection", "prot": "Protection", "vengeance": "Vengeance",
}

// A slot is one player in a comp rule.
type compSlot struct {
	class  string // "" = any class
	spec   string // "" = any spec of the class
	healer int    // 1 = must be a healer, -1 = must not be, 0 = either
}

type compRule struct {
	Name  string
	Slots []compSlot
}

func (s compSlot) matches(sp Spec) bool {
	if s.class != "" && s.class != sp.Class {
		return false
	}
	if s.spec != "" && s.spec != sp.Name {
		return false
	}
	if s.healer == 1 && !sp.Healer {
		return false
	}
	if s.healer == -1 && sp.Healer {
		return false
	}
	return true
}

func (s compSlot) score() int {
	n := 0
	if s.class != "" {
		n += 2
	}
	if s.spec != "" {
		n += 2
	}
	if s.healer != 0 {
		n++
	}
	return n
}

func parseSlot(tok string) (compSlot, error) {
	tok = strings.Join(strings.Fields(tok), " ")
	t := strings.ToLower(tok)
	if t == "" {
		return compSlot{}, fmt.Errorf("empty part")
	}
	if t == "any healer" || t == "healer" {
		return compSlot{healer: 1}, nil
	}
	if t == "any" || t == "anyone" {
		return compSlot{}, nil
	}
	healer := -1
	if strings.HasSuffix(t, " healer") {
		healer = 1
		t = strings.TrimSuffix(t, " healer")
	}
	// Find the class at the end ("feral druid", "death knight", "priest").
	var class, rest string
	bestLen := 0
	for alias, c := range classAliases {
		if (t == alias || strings.HasSuffix(t, " "+alias)) && len(alias) > bestLen {
			class, rest, bestLen = c, strings.TrimSpace(strings.TrimSuffix(t, alias)), len(alias)
		}
	}
	if class == "" {
		return compSlot{}, fmt.Errorf("don't know the class in %q", tok)
	}
	slot := compSlot{class: class, healer: healer}
	if rest != "" {
		spec, ok := specAliases[rest]
		if !ok {
			return compSlot{}, fmt.Errorf("don't know the spec %q in %q", rest, tok)
		}
		found := false
		for _, sp := range specs {
			if sp.Class == class && sp.Name == spec {
				found = true
				if sp.Healer {
					slot.healer = 1
				} else if healer != 1 {
					slot.healer = 0
				}
			}
		}
		if !found {
			return compSlot{}, fmt.Errorf("%s isn't a %s spec", spec, class)
		}
		slot.spec = spec
	}
	return slot, nil
}

func parseCompRule(name, def string) (compRule, error) {
	var slots []compSlot
	for _, part := range strings.Split(def, "+") {
		s, err := parseSlot(part)
		if err != nil {
			return compRule{}, err
		}
		slots = append(slots, s)
	}
	return compRule{Name: name, Slots: slots}, nil
}

// Well-known 3v3 comp names. People can add or override these in Settings.
var defaultComps = [][2]string{
	{"RMP", "Rogue + Mage + Priest healer"},
	{"RLS", "Rogue + Warlock + Shaman healer"},
	{"RPS", "Rogue + Shadow Priest + Shaman healer"},
	{"MLS", "Mage + Warlock + Shaman healer"},
	{"MLP", "Mage + Warlock + Priest healer"},
	{"LSD", "Warlock + Elemental Shaman + Druid healer"},
	{"TSG", "Warrior + Death Knight + any healer"},
	{"Cupid", "Hunter + Retribution Paladin + any healer"},
	{"Jungle", "Hunter + Feral Druid + any healer"},
	{"Thug", "Rogue + Hunter + any healer"},
	{"KFC", "Warrior + Hunter + any healer"},
	{"PHD", "Hunter + Death Knight + any healer"},
	{"Beast Cleave", "Hunter + Enhancement Shaman + any healer"},
	{"Shadowplay", "Warlock + Shadow Priest + any healer"},
	{"Scatterplay", "Hunter + Shadow Priest + any healer"},
	{"Godcomp", "Shadow Priest + Mage + any healer"},
	{"Thunder Cleave", "Warrior + Elemental Shaman + any healer"},
	{"Turbo", "Warrior + Enhancement Shaman + any healer"},
	{"Kitty Cleave", "Warrior + Feral Druid + any healer"},
	{"Walking Dead", "Death Knight + Windwalker Monk + any healer"},
	{"Hero Cleave", "Death Knight + Havoc Demon Hunter + any healer"},
	{"Batman", "Warrior + Rogue + any healer"},
}

// CompNamer names teams from their specs.
type CompNamer struct {
	rules []compRule
}

// NewCompNamer builds the rule list. User rules come first and replace a
// default with the same name. Bad user rules are reported and skipped.
func NewCompNamer(user map[string]string) (*CompNamer, []string) {
	var warnings []string
	n := &CompNamer{}
	names := make([]string, 0, len(user))
	for k := range user {
		names = append(names, k)
	}
	sort.Strings(names)
	taken := map[string]bool{}
	for _, name := range names {
		r, err := parseCompRule(name, user[name])
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("compNames %q: %v", name, err))
			continue
		}
		n.rules = append(n.rules, r)
		taken[strings.ToLower(name)] = true
	}
	for _, d := range defaultComps {
		if taken[strings.ToLower(d[0])] {
			continue
		}
		r, err := parseCompRule(d[0], d[1])
		if err != nil {
			panic(err) // a bug in the defaults
		}
		n.rules = append(n.rules, r)
	}
	return n, warnings
}

// ruleMatches checks that each slot can be given a different player.
func ruleMatches(slots []compSlot, team []Spec) bool {
	if len(slots) != len(team) {
		return false
	}
	used := make([]bool, len(team))
	var try func(i int) bool
	try = func(i int) bool {
		if i == len(slots) {
			return true
		}
		for j := range team {
			if !used[j] && slots[i].matches(team[j]) {
				used[j] = true
				if try(i + 1) {
					return true
				}
				used[j] = false
			}
		}
		return false
	}
	return try(0)
}

// Name returns the comp name for a team, or short spec labels joined
// (DPS first, healer last) when no rule matches, e.g. "Hunter DH Disc".
func (n *CompNamer) Name(team []Spec) string {
	best, bestScore := "", -1
	for _, r := range n.rules {
		if !ruleMatches(r.Slots, team) {
			continue
		}
		score := 0
		for _, s := range r.Slots {
			score += s.score()
		}
		// Most specific rule wins; on a tie the earlier one (user rules come first).
		if score > bestScore {
			best, bestScore = r.Name, score
		}
	}
	if best != "" {
		return best
	}
	sorted := append([]Spec(nil), team...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Healer != sorted[j].Healer {
			return !sorted[i].Healer
		}
		return sorted[i].Short < sorted[j].Short
	})
	parts := make([]string, len(sorted))
	for i, s := range sorted {
		parts[i] = s.Short
	}
	return strings.Join(parts, " ")
}
