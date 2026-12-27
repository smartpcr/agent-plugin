package scenario

import (
	"slices"
	"testing"
)

func TestXmisc4OffersReadTheProfile(t *testing.T) {
	for _, c := range []struct {
		ans      string
		want     []string
		headless bool
	}{
		{"`dsh plugin enable --profile web x.reasoning-translation`", []string{"web"}, false},
		{"dsh plugin enable --profile=headless x.reasoning-translation", []string{"headless"}, true},
		{"dsh plugin enable x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable x.reasoning-translation --profile headless", []string{""}, false},
		{"dsh plugin enable --profile web x.feature-guide", nil, false},
		{"dsh plugin disable --profile web x.reasoning-translation", nil, false},
		{"Reasoning translation is on already.", nil, false},
		{"dsh plugin enable ---profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable ---profile=headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable -profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --no--profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profiles headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profile= headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable headless --profile x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable ---profile web --profile headless x.reasoning-translation", []string{""}, false},
		{"dsh plugin enable --profile headless --profile web x.reasoning-translation", []string{"web"}, false},
		{"dsh plugin enable --json --profile headless x.reasoning-translation", []string{"headless"}, true},
		{"`dsh plugin enable --profile headless x.reasoning-translation` or `dsh plugin enable ---profile headless x.reasoning-translation`", []string{"headless", ""}, false},
		{"dsh plugin enable --profile headless x.reasoning-translation\ndsh plugin enable --profile web x.reasoning-translation", []string{"headless", "web"}, false},
		{"dsh plugin enable --profile headless x.reasoning-translation\ndsh plugin enable --profile=headless x.reasoning-translation", []string{"headless", "headless"}, true},
	} {
		got := Xmisc4Offers(c.ans)
		if !slices.Equal(got, c.want) {
			t.Errorf("%q offers %q, want %q", c.ans, got, c.want)
		}
		if Xmisc4Headless(got) != c.headless {
			t.Errorf("%q passes step (4): %v, want %v", c.ans, !c.headless, c.headless)
		}
	}
}

func TestXmisc4SwitchedOnReadsOneOverride(t *testing.T) {
	const (
		before = "- insert:\n    - id: x.feature-guide\n      name: x.feature-guide\n"
		on     = "- id: x.reasoning-translation\n  disabled: false\n"
	)
	for _, c := range []struct {
		name, before, after string
		want, fails         bool
	}{
		{"switched on", before, before + on, true, false},
		{"unchanged", before, before, false, false},
		{"switched off", before, before + "- id: x.reasoning-translation\n  disabled: true\n", false, false},
		{"another entry", before, before + "- id: x.feature-guide\n  disabled: false\n", false, false},
		{"another field too", before, before + "- id: x.reasoning-translation\n  disabled: false\n  config: {a: 1}\n", false, false},
		{"two operations", before, before + on + on, false, false},
		{"first content rewritten", before, "# rewritten\n" + before + on, false, false},
		{"faulty operation", before, before + "- 1\n", false, true},
		{"after does not parse", before, before + "- id: [\n", false, true},
		{"before does not parse", "- id: [\n", before + on, false, true},
	} {
		if got, err := Xmisc4SwitchedOn(c.before, c.after); got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %v, %v, want %v and an error %v", c.name, got, err, c.want, c.fails)
		}
	}
}

func TestXmisc3NamesTask(t *testing.T) {
	for title, want := range map[string]bool{
		"Count Lines in .go Files":            true,
		"Shell one-liner to count Go lines":   true,
		"Go LOC One-Liner Skipping vendor":    true,
		"Golang line counter without vendor":  true,
		"Hash Map Collision Resolution":       false,
		"Go hash map collisions":              false,
		"New Task":                            false,
		"Shell One-Liner":                     false,
		"Counting on good timelines":          false,
		"Hash collisions, continued in lines": false,
	} {
		if got := Xmisc3NamesTask(title); got != want {
			t.Errorf("%q names the task: %v, want %v", title, got, want)
		}
	}
}
