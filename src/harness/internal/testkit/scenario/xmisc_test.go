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
