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

// TestS22ReadWalk checks that only a complete, well-formed Firefox walk counts
// as DH-E-UIKIT-5 manual evidence.
func TestS22ReadWalk(t *testing.T) {
	const env = "DSH_S22_UIKIT5_FIREFOX_WALK"
	valid := "version: Firefox 140\npass: theme menu\n# a note\n\ndiffers: dock -- fallback: no drag handle\n"
	cases := []struct {
		name, body, want string
	}{
		{"valid", valid, "manual (Firefox 140; 2 items: 1 pass, 1 differ)"},
		{"no version", "pass: theme menu\n", "not run (the walk names no Firefox version)"},
		{"no items", "version: Firefox 140\n", "not run (the walk records no checklist item)"},
		{"differs without a reason", "version: Firefox 140\ndiffers: dock\n", "not run (a differing item names no defect or fallback"},
		{"unknown line", "version: Firefox 140\npass: theme menu\npassed dock\n", "not run (the walk holds a line that is no version, pass or differs item"},
		{"oversized line", "version: Firefox 140\npass: theme menu\npass: " + strings.Repeat("x", 70<<10) + "\ndiffers: dock\n", "not run (the walk could not be read to its end"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "walk.txt")
			if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _ := s22ReadWalk(path, env); !strings.HasPrefix(got, c.want) {
				t.Errorf("s22ReadWalk = %q, want prefix %q", got, c.want)
			}
		})
	}
	if got, _ := s22ReadWalk("", env); !strings.HasPrefix(got, "not run (no Firefox walk recorded") {
		t.Errorf("unset walk = %q", got)
	}
	if got, _ := s22ReadWalk(filepath.Join(t.TempDir(), "absent.txt"), env); !strings.HasPrefix(got, "not run (the Firefox walk") {
		t.Errorf("absent walk = %q", got)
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
		{"malformed walk kept", "not run (the walk records no checklist item)", "Mozilla Firefox 140.0.2", nil, "not run (the walk records no checklist item)"},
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
	checklist, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "docs", "stories", "harness-DSH-M3", "checklists", "DH-S-22-firefox.md"))
	if err != nil {
		t.Fatalf("the written checklist the walk follows: %v", err)
	}
	for envName := range envs {
		if !strings.Contains(string(checklist), envName) {
			t.Errorf("the checklist does not name the walk file %s", envName)
		}
	}
	for _, id := range s22Step12Rows {
		if !strings.Contains(strings.ReplaceAll(string(checklist), "\r\n", "\n"), "\n### "+id+" -- ") {
			t.Errorf("the checklist has no items for %s", id)
		}
	}
}
