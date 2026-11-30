//go:build e2e

package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestS22ReadWalk checks that only a complete, well-formed Firefox walk of the
// row's checklist items counts as manual evidence.
func TestS22ReadWalk(t *testing.T) {
	const env = "DSH_S22_UIKIT5_FIREFOX_WALK"
	items := []string{"uikit5.banner", "uikit5.popover", "uikit5.icons"}
	valid := "version: Firefox 140\npass: uikit5.banner\n# a note\n\ndiffers: uikit5.popover -- fallback: centred\npass: uikit5.icons\n"
	cases := []struct {
		name, body, want string
	}{
		{"valid", valid, "manual (Firefox 140; 3 items: 2 pass, 1 differ)"},
		{"no version", "pass: uikit5.banner\npass: uikit5.popover\npass: uikit5.icons\n", "not run (the walk names no Firefox version)"},
		{"no items", "version: Firefox 140\n", "not run (the walk misses checklist items uikit5.banner, uikit5.popover, uikit5.icons)"},
		{"one arbitrary pass", "version: Firefox 140\npass: uikit5.banner\n", "not run (the walk misses checklist items uikit5.popover, uikit5.icons)"},
		{"empty pass", "version: Firefox 140\npass:\npass: uikit5.banner\n", "not run (the walk holds an item line naming no item"},
		{"empty differs item", "version: Firefox 140\ndiffers:  -- broken\n", "not run (a differing item names no defect or fallback"},
		{"duplicate", strings.Replace(valid, "pass: uikit5.icons", "pass: uikit5.banner", 1), "not run (the walk names item uikit5.banner twice)"},
		{"pass and differs of one item", valid + "differs: uikit5.icons -- no glyph\n", "not run (the walk names item uikit5.icons twice)"},
		{"another row's item", valid + "pass: api1.cut\n", "not run (the walk names api1.cut, no item of this row's checklist)"},
		{"free text item", valid + "pass: theme menu\n", "not run (the walk names theme menu, no item"},
		{"differs without a reason", "version: Firefox 140\ndiffers: uikit5.banner\n", "not run (a differing item names no defect or fallback"},
		{"differs with an empty reason", "version: Firefox 140\ndiffers: uikit5.banner -- \n", "not run (a differing item names no defect or fallback"},
		{"unknown line", valid + "passed uikit5.icons\n", "not run (the walk holds a line that is no version, pass or differs item"},
		{"oversized line", "version: Firefox 140\npass: uikit5.banner\npass: " + strings.Repeat("x", 70<<10) + "\n", "not run (the walk could not be read to its end"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "walk.txt")
			if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _ := s22ReadWalk(path, env, items); !strings.HasPrefix(got, c.want) {
				t.Errorf("s22ReadWalk = %q, want prefix %q", got, c.want)
			}
		})
	}
	if got, _ := s22ReadWalk("", env, items); !strings.HasPrefix(got, "not run (no Firefox walk recorded") {
		t.Errorf("unset walk = %q", got)
	}
	if got, _ := s22ReadWalk(filepath.Join(t.TempDir(), "absent.txt"), env, items); !strings.HasPrefix(got, "not run (the Firefox walk") {
		t.Errorf("absent walk = %q", got)
	}
}

// TestS22ChecklistItems checks that a row's items are read from its own section
// only, and that a missing section or an ID listed twice is refused.
func TestS22ChecklistItems(t *testing.T) {
	src := "# T\n\n- `x.y`: outside any row\n\n### DH-E-A-1 -- a\n\n- `a1.one`: first\n- `a1.two`: second,\n  wrapped\n\n### DH-E-B-1 -- b\n\n- `b1.one`: other row\n"
	if got, err := s22ChecklistItems(src, "DH-E-A-1"); err != nil || !slices.Equal(got, []string{"a1.one", "a1.two"}) {
		t.Errorf("items of DH-E-A-1 = %q, %v", got, err)
	}
	if _, err := s22ChecklistItems(src, "DH-E-C-1"); err == nil {
		t.Error("a row with no section has items")
	}
	if _, err := s22ChecklistItems(src+"- `a1.one`: again\n", "DH-E-B-1"); err == nil {
		t.Error("an item ID listed twice is accepted")
	}
}

// TestS22Resolve checks that the catalogue refuses a bridged target that
// neither exists under its row's marker nor is owed by a later stage.
func TestS22Resolve(t *testing.T) {
	decls := map[string]string{"TestHere": "DH-E-A-1", "TestOther": "DH-E-B-1", "TestUnmarked": ""}
	owed := map[string]string{"DH-E-C-1": "Stage 5.5", "DH-E-A-1": "Stage 5.6"}
	cases := []struct {
		id, what, want, err string
	}{
		{"DH-E-B-1", "TestOther", "authored", ""},
		{"DH-E-W-1", "TestUnmarked,TestOther", "", "marks //dsh:scenario DH-E-B-1"},
		{"DH-E-W-1", "TestUnmarked", "authored", ""},
		{"DH-E-X-1", "manual", "manual", ""},
		{"DH-E-C-1", "TestLater", "owed:Stage-5.5", ""},
		{"DH-E-B-1", "TestTypo", "", "does not declare and no later stage owes"},
		{"DH-E-B-1", "TestHere", "", "marks //dsh:scenario DH-E-A-1"},
		{"DH-E-A-1", "TestHere", "", "already exists; drop it from s22Owed"},
	}
	for _, c := range cases {
		got, err := s22Resolve(c.id, c.what, decls, owed)
		switch {
		case c.err == "" && (err != nil || got != c.want):
			t.Errorf("s22Resolve(%s, %s) = %q, %v; want %q", c.id, c.what, got, err, c.want)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("s22Resolve(%s, %s) error %v, want one containing %q", c.id, c.what, err, c.err)
		}
	}
}

// TestS22CheckInstalled checks that a Firefox row is manual only when Firefox is
// on the lane machine and the walk names its installed version.
func TestS22CheckInstalled(t *testing.T) {
	const walk = "manual (Firefox 140.0.2; 2 items: 1 pass, 1 differ)"
	cases := []struct {
		name, result, installed string
		probeErr                error
		want                    string
	}{
		{"installed version", walk, "Mozilla Firefox 140.0.2", nil, walk},
		{"firefox absent", walk, "", errors.New(s22FirefoxEnv + " is unset"), "not run (firefox absent: DSH_FIREFOX is unset)"},
		{"absent before a missing walk", "not run (no Firefox walk recorded: X is unset)", "", errors.New("no binary"), "not run (firefox absent: no binary)"},
		{"other version", walk, "Mozilla Firefox 141.0", nil, "not run (the walk names Firefox 140.0.2 but DSH_FIREFOX is Mozilla Firefox 141.0)"},
		{"version prefix only", "manual (Firefox 140; 1 items: 1 pass, 0 differ)", "Mozilla Firefox 140.0.2", nil, "not run (the walk names Firefox 140 but"},
		{"malformed walk kept", "not run (the walk misses checklist items uikit5.icons)", "Mozilla Firefox 140.0.2", nil, "not run (the walk misses checklist items uikit5.icons)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := s22CheckInstalled(c.result, c.installed, c.probeErr); !strings.HasPrefix(got, c.want) {
				t.Errorf("s22CheckInstalled = %q, want prefix %q", got, c.want)
			}
		})
	}
}

// TestS22Step12Feature checks that the DH-E-UIKIT-5 feature records every row of
// step 22.12 once per browser -- each Firefox walk in its own scenario from its
// own file, every Safari leg not run (macos-return-stage) -- that the binding
// refuses any other row, and that a recorded row carries the leg the gate owes.
func TestS22Step12Feature(t *testing.T) {
	data, err := os.ReadFile("dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5.feature")
	if err != nil {
		t.Fatal(err)
	}
	walk, safari := regexp.MustCompile(s22WalkRe), regexp.MustCompile(s22SafariRe)
	_, scenarios := s22ParseFeature(string(data))
	var walked, safariRows []string
	envs := map[string]bool{}
	for i, steps := range scenarios {
		n := 0
		for _, s := range steps {
			text := s22StepLine.FindStringSubmatch(s)[2]
			if m := walk.FindStringSubmatch(text); m != nil {
				n++
				walked = append(walked, m[1])
				if envs[m[2]] {
					t.Errorf("walk file %s is read for two rows", m[2])
				}
				envs[m[2]] = true
			}
			if m := safari.FindStringSubmatch(text); m != nil {
				safariRows = append(safariRows, m[1])
				if m[2] != "macos-return-stage" {
					t.Errorf("Safari leg of %s reads not run (%s), want macos-return-stage", m[1], m[2])
				}
			}
		}
		if n > 1 {
			t.Errorf("scenario %d walks %d rows; one failing walk would skip the rest", i+1, n)
		}
	}
	for name, got := range map[string][]string{"Firefox": walked, "Safari": safariRows} {
		if !slices.Equal(got, s22Step12Rows) {
			t.Errorf("%s legs recorded for %v, want %v", name, got, s22Step12Rows)
		}
	}
	for _, row := range s22Step12Rows {
		if err := s22ManualRow("DH-E-UIKIT-5", row); err != nil {
			t.Error(err)
		}
	}
	if s22ManualRow("DH-E-UIKIT-5", "DH-E-UICORE-1") == nil || s22ManualRow("DH-E-UICONV-1", "DH-E-API-1") == nil {
		t.Error("the manual binding accepts a row step 22.12 does not record")
	}
	row := s22Row("DH-E-API-1", "firefox", "replay", "linux/amd64", "0a1b2c3", "manual (Firefox 140.0.2; 1 items: 1 pass, 0 differ)", "x.txt")
	if cells := strings.Split(strings.Trim(row, "|"), "|"); len(cells) != 9 || strings.TrimSpace(cells[2]) != "acceptance" || strings.TrimSpace(cells[3]) != "required" {
		t.Errorf("row %q: want venue acceptance and leg required, the form harness-gate owes", row)
	}
	checklist, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", s22Checklist))
	if err != nil {
		t.Fatalf("the written checklist the walk follows: %v", err)
	}
	for envName := range envs {
		if !strings.Contains(string(checklist), envName) {
			t.Errorf("the checklist does not name the walk file %s", envName)
		}
	}
	for _, id := range s22Step12Rows {
		if items, err := s22ChecklistItems(string(checklist), id); err != nil {
			t.Error(err)
		} else if len(items) < 2 {
			t.Errorf("the checklist gives %s %d items, want the flow's steps", id, len(items))
		}
	}
}
