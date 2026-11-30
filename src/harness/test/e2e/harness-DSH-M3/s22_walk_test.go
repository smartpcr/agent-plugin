//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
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
