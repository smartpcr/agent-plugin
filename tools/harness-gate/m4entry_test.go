package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m4EntryRoot is a repository root with an acceptance index (built-through DH-S-11)
// and a record reading "Closure status: closed at c0ffee1" for each stage of closed. Closing
// DH-S-14, DH-S-16 and DH-S-23..DH-S-31 with DH-S-17 and DH-S-18 leaves DH-S-22 as
// the only stage a scored DH-S-32 run waits for.
func m4EntryRoot(t *testing.T, closed ...string) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), "built-through: DH-S-11\nstages:\n  DH-S-22: []\n  DH-S-32: []\n")
	for _, s := range closed {
		story, _ := closure.StageStory(s)
		writeFile(t, filepath.Join(root, filepath.FromSlash(closure.RecordPath(story, s))), "# "+s+"\n\nClosure status: closed at c0ffee1\n")
	}
	return root
}

var m4BeforeD1 = []string{"DH-S-14", "DH-S-16", "DH-S-17", "DH-S-18", "DH-S-23", "DH-S-24", "DH-S-25", "DH-S-26", "DH-S-29", "DH-S-30", "DH-S-31"}

// Scenario: Acceptance run refused before M3 closes, through the entry subcommand:
// DH-S-22 has no closed record (step 22.12 open), so a scored DH-S-32 run is refused
// naming DH-S-22 and step 22.12, and a DH-S-23 build start is admitted (D-1, M4-C-1).
func TestM4EntryRefusesScoredRunBeforeM3Closes(t *testing.T) {
	root := m4EntryRoot(t, m4BeforeD1...)
	var out, errb bytes.Buffer
	code := runEntry([]string{"--root", root, "--story", "harness:DSH-M4", "--stage", "DH-S-32", "--scored"}, &out, &errb)
	if code != 1 || !strings.Contains(out.String(), "1 blocker") ||
		!m4Contains(out.String(), "scored run of DH-S-32 refused", "DH-S-22 has no closed ClosureRecord", "step 22.12 (", "D-1, M4-C-1") {
		t.Errorf("scored DH-S-32: exit %d, want 1 with the one D-1 refusal naming step 22.12:\n%s%s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := runEntry([]string{"--root", root, "--story", "harness:DSH-M4", "--stage", "DH-S-23"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "DH-S-23 build start admitted") {
		t.Errorf("DH-S-23 build start: exit %d, want 0 admitted:\n%s%s", code, out.String(), errb.String())
	}
	// Once DH-S-22 closes the scored run is admitted.
	out.Reset()
	closed := m4EntryRoot(t, append(m4BeforeD1, "DH-S-22")...)
	if code := runEntry([]string{"--root", closed, "--story", "harness:DSH-M4", "--stage", "DH-S-32", "--scored"}, &out, &errb); code != 0 {
		t.Errorf("scored DH-S-32 with DH-S-22 closed: exit %d, want 0:\n%s%s", code, out.String(), errb.String())
	}
}

// The harness:DSH-M4 entry has no story-wide form, takes only its stages and steps,
// and its flags belong to it alone.
func TestM4EntryUsage(t *testing.T) {
	root := m4EntryRoot(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--story", "harness:DSH-M4"}, "--stage DH-S-23..DH-S-48 is required"},
		{[]string{"--story", "harness:DSH-M4", "--stage", "DH-S-22"}, "no harness:DSH-M4 entry line"},
		{[]string{"--story", "harness:DSH-M4", "--stage", "DH-S-27", "--step", "28.3"}, "not a step of DH-S-27"},
		{[]string{"--story", "harness:DSH-M3", "--scored"}, "harness:DSH-M4 flags"},
	} {
		var out, errb bytes.Buffer
		if code := runEntry(append([]string{"--root", root}, tc.args...), &out, &errb); code != 2 || !strings.Contains(errb.String(), tc.want) {
			t.Errorf("entry %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, errb.String(), tc.want)
		}
	}
}

// A scenarios run of an M4 stage is scored: its entry gate comes first and refuses a
// DH-S-32 run while DH-S-22 is open, so preflight never starts; DH-S-17's gates are
// unchanged.
func TestM4ScenarioGatesRefuseBeforeM3Closes(t *testing.T) {
	c := &Config{Root: m4EntryRoot(t, m4BeforeD1...)}
	var out bytes.Buffer
	results := Run(context.Background(), &out, c.ScenarioGates("DH-S-32", (&countingProbe{}).probe))
	if len(results) != 1 || results[0].Name != "entry" || results[0].Passed() ||
		!m4Contains(out.String(), "entry: refused: DH-S-32", "DH-S-22", "step 22.12", "no scenario may start") {
		t.Errorf("DH-S-32 scenarios: results %+v, want the entry gate alone, failed naming DH-S-22 and step 22.12:\n%s", results, out.String())
	}
	if g := c.ScenarioGates("DH-S-17", nil); len(g) != 2 || g[0].Name != "preflight" {
		t.Errorf("DH-S-17 gates %d, first %q; want preflight and scenarios", len(g), g[0].Name)
	}
}

func m4Contains(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// An admitted scored DH-S-32 run cites the closure commit of each closed
// prerequisite (tech-spec sec. 3.1), over the committed closure fixture.
func TestM4EntryCitesClosureCommits(t *testing.T) {
	root := filepath.Join("closure", "testdata", "dhs32_entry", "closed")
	var out, errb bytes.Buffer
	if code := runEntry([]string{"--story", m4Story, "--stage", "DH-S-32", "--scored", "--root", root}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, want 0: %s%s", code, out.String(), errb.String())
	}
	for _, want := range []string{"admitted", "DH-S-17 closed at 17b2e4f", "DH-S-18 closed at 18a0c1d", "DH-S-22 closed at 22c9d07"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}
