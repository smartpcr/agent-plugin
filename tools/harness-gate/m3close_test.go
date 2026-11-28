package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m3Trees are the immutable M3 fixture trees of implementation-plan Stage 1.2 under
// testdata/closure/m3; each holds an acceptance index and the four M3 stage records.
var m3Trees = []string{"real_model_replay", "manual_row", "multi_browser", "boot1_one_leg", "guarded_missing", "guarded_bad_leg", "ready_open"}

// m3Commands are the subcommands run on every M3 tree, with --root appended.
var m3Commands = [][]string{
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-21", "--built"},
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
	{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built"},
	{"milestone", "--story", "harness:DSH-M3"},
}

func runM3(t *testing.T, tree string, cmd []string) (int, string, string) {
	t.Helper()
	root := closureTree(t, filepath.Join("testdata", "closure", "m3", tree))
	return runClosureGate(t, append(append([]string{}, cmd...), "--root", root)...)
}

// TestM3ClosureGolden runs ready, close and milestone over the M3 fixture trees; the
// committed golden is the oracle for each command's exit code and stdout.
func TestM3ClosureGolden(t *testing.T) {
	var got strings.Builder
	for _, tree := range m3Trees {
		for _, cmd := range m3Commands {
			code, stdout, stderr := runM3(t, tree, cmd)
			fmt.Fprintf(&got, "== %s: %s (exit %d)\n%s", tree, strings.Join(cmd, " "), code, stdout)
			if stderr != "" {
				fmt.Fprintf(&got, "stderr: %s", stderr)
			}
		}
	}
	golden := filepath.Join("testdata", "closure", "m3", "expected.golden")
	if *updateGolden {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI: regenerate the golden locally and review the diff")
		}
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update locally to create it): %v", err)
	}
	if norm := strings.ReplaceAll(string(want), "\r\n", "\n"); norm != got.String() {
		t.Errorf("M3 closure output differs from %s\n--- got\n%s--- want\n%s", golden, got.String(), norm)
	}
}

// The outcomes the golden records, asserted directly so a regenerated golden cannot
// silently flip a refusal into a pass.
func TestM3ClosureExitCodes(t *testing.T) {
	s22, s21, s19, close19, milestone := m3Commands[0], m3Commands[1], m3Commands[2], m3Commands[3], m3Commands[4]
	cases := []struct {
		tree    string
		cmd     []string
		code    int
		markers []string
	}{
		{"ready_open", s19, 0, []string{": ready;", "it reads open"}},
		{"ready_open", close19, 1, []string{"REFUSED " + closure.NotYetClosed}},
		{"ready_open", s22, 0, []string{": ready;"}},
		{"ready_open", s21, 0, []string{": ready;"}},
		{"ready_open", milestone, 0, []string{"harness:DSH-M3 M3: reached"}},
		{"real_model_replay", s22, 1, []string{"DH-E-HUMAN-1: replay evidence cannot close a real-model row (M3-C-6)", "[chromium]"}},
		{"real_model_replay", milestone, 1, []string{"M3 refused: DH-S-22 is not closed"}},
		{"manual_row", s22, 1, []string{"DH-E-UIKIT-5 [firefox]", "M3-C-7"}},
		{"multi_browser", s22, 1, []string{"DH-E-WEBAPP-5 [Windows] (venue acceptance, leg required) has no row"}},
		{"boot1_one_leg", s22, 1, []string{"DH-E-BOOT-1 [Windows 11] (venue acceptance, leg required) has no row"}},
		{"guarded_missing", milestone, 1, []string{"guarded scenarios of DH-S-19", "DH-E-STORAGE-1 [Linux (WSL)]"}},
		{"guarded_bad_leg", s19, 1, []string{`leg "linux" is neither required nor recorded`}},
	}
	for _, c := range cases {
		code, stdout, stderr := runM3(t, c.tree, c.cmd)
		if code != c.code || !m3Contains(stdout, c.markers) {
			t.Errorf("%s: %s: exit %d, want %d with %q\nstdout:\n%sstderr:\n%s", c.tree, strings.Join(c.cmd, " "), code, c.code, c.markers, stdout, stderr)
		}
	}
}

func m3Contains(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
