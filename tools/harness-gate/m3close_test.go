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
// testdata/closure/m3; each holds an acceptance index and the four M3 stage records,
// and runs over the closed M1 and M2 records of testdata/entry/m3/m2_closed.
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
	return runClosureGate(t, append(append([]string{}, cmd...), "--root", m3EnteredTree(t, tree))...)
}

// m3EnteredTree is the M3 fixture tree laid over testdata/entry/m3/m2_closed, so the
// M3 entry holds (M3-DEC-1: ready, close and records refuse M3 records that precede
// it) and each tree is judged on its M3 records alone. The index is m2_closed's M2
// stages and built-through followed by the tree's own stages.
func m3EnteredTree(t *testing.T, tree string) string {
	t.Helper()
	root := closureTree(t, filepath.Join("testdata", "entry", "m3", "m2_closed"))
	src := filepath.Join("testdata", "closure", "m3", tree)
	if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
	read := func(dir string) string {
		b, err := os.ReadFile(filepath.Join(dir, "test", "harness", "acceptance-index.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	m2, m3 := read(root), read(src)
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		t.Fatalf("cannot merge the indexes of m2_closed and %s", tree)
	}
	if err := os.WriteFile(filepath.Join(root, "test", "harness", "acceptance-index.yaml"), []byte(head+stages), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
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

// Scenario "Close refuses a record still open" (Stage 2.12): over ready_open, ready
// exits 0 and close refuses not-yet-closed; once the DH-S-19 status line alone is
// edited to "Closure status: closed at <sha>", the same close exits 0.
func TestM3CloseAfterStatusLineCloses(t *testing.T) {
	root := m3EnteredTree(t, "ready_open")
	ready, closeCmd := m3Commands[2], m3Commands[3]
	run := func(cmd []string) (int, string, string) {
		return runClosureGate(t, append(append([]string{}, cmd...), "--root", root)...)
	}
	if code, stdout, stderr := run(ready); code != 0 {
		t.Fatalf("ready: exit %d, want 0\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	if code, stdout, _ := run(closeCmd); code != 1 || !strings.Contains(stdout, "REFUSED "+closure.NotYetClosed) {
		t.Fatalf("close over the open record: exit %d, want 1 with %s\nstdout:\n%s", code, closure.NotYetClosed, stdout)
	}

	rec := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-19.md")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	const open, closed = "Closure status: open\n", "Closure status: closed at 0123abcd\n"
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.Count(src, open) != 1 {
		t.Fatalf("%s holds %d %q lines, want 1", rec, strings.Count(src, open), open)
	}
	if err := os.WriteFile(rec, []byte(strings.Replace(src, open, closed, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := run(closeCmd)
	if code != 0 || !strings.Contains(stdout, `: closed; every ready condition holds and the status line reads "closed at 0123abcd"`) {
		t.Errorf("close after the status line reads closed: exit %d, want 0\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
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
