package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// Scenario "Close refuses a record still open" (Stage 2.12). Its first half, ready
// exiting 0 and close refusing not-yet-closed over ready_open, is rows 1-2 of
// TestM3ClosureExitCodes; this test adds the second: once the DH-S-19 status line
// alone is edited to "Closure status: closed at <sha>", the same close exits 0.
func TestM3CloseAfterStatusLineCloses(t *testing.T) {
	root := m3EnteredTree(t, "ready_open")
	closeCmd := m3Commands[3]
	run := func(cmd []string) (int, string, string) {
		return runClosureGate(t, append(append([]string{}, cmd...), "--root", root)...)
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

// Scenario "Built check over the live record" (Stage 2.12; proof: golden over the
// committed live record and index, state-relative). Whatever the committed state,
// `ready --story harness:DSH-M3 --stage DH-S-19 --built` on the repository agrees with
// m3S19Oracle (assertM3S19ReadyAgrees). Coverage and the m3-unconfirmed-defaults
// citation (M3-DOD-5) are record obligations the gate does not read, so they are
// asserted of the live record whenever ready exits 0.
func TestM3ReadyBuiltLiveRecordS19(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	code, stdout, unmet := assertM3S19ReadyAgrees(t, root)
	t.Logf("live ready DH-S-19 --built (exit %d):\n%s", code, stdout)
	if code == 0 {
		for _, u := range unmet {
			t.Errorf("ready exits 0 but the live record leaves %s unmet", u.what)
		}
	}
}

// The oracle over the M3 fixture trees and over damaged copies of ready_open (each
// breaking one condition the gate owns), so the live check is not vacuous while the
// repository holds no M3 record.
func TestM3ReadyBuiltOracleOverFixtures(t *testing.T) {
	for _, tree := range m3Trees {
		t.Run(tree, func(t *testing.T) { assertM3S19ReadyAgrees(t, m3EnteredTree(t, tree)) })
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"step without commit", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", "step 19.4"},
		{"storage replay", "| real-model | scratch home |", "| replay | scratch home |", "DH-E-STORAGE-1"},
		{"storage not run", "| 0a1b2c3 | passed | run-dh-e-storage-1.txt |", "|  | not run (later) |  |", "DH-E-STORAGE-1"},
		{"manual check unseen", "| seen as described | operator | 0a1b2c3 | `manual` |\n| 19.2", "|  | operator | 0a1b2c3 | `manual` |\n| 19.2", "the event stream opened"},
		{"owner default unconfirmed", "| confirmed as is | owner |", "|  | owner |", "The six continuation failure codes"},
	} {
		t.Run("ready_open/"+tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "ready_open")
			rec := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-19.md")
			b, err := os.ReadFile(rec)
			if err != nil {
				t.Fatal(err)
			}
			src := strings.ReplaceAll(string(b), "\r\n", "\n")
			if strings.Count(src, tc.old) != 1 {
				t.Fatalf("fixture holds %d %q, want 1", strings.Count(src, tc.old), tc.old)
			}
			if err := os.WriteFile(rec, []byte(strings.Replace(src, tc.old, tc.new, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			code, stdout, _ := assertM3S19ReadyAgrees(t, root)
			if code != 1 || !strings.Contains(stdout, tc.want) {
				t.Errorf("exit %d, want 1 naming %q\n%s", code, tc.want, stdout)
			}
		})
	}
}

// assertM3S19ReadyAgrees runs `ready --story harness:DSH-M3 --stage DH-S-19 --built`
// on root and checks it against the files under root: while M3 has no evidence record
// it exits 1 naming the absent record; when records exist before the M3 entry passes,
// exit 1 naming M3-DEC-1; otherwise it exits 0 if and only if m3S19Oracle finds every
// gate condition met, and each unmet gate condition is named by a blocker. It returns
// the exit code, stdout and the conditions the oracle finds unmet.
func assertM3S19ReadyAgrees(t *testing.T, root string) (int, string, []m3Condition) {
	t.Helper()
	code, stdout, stderr := runClosureGate(t, "ready", "--story", "harness:DSH-M3", "--stage", "DH-S-19", "--built", "--root", root)
	if code == 2 {
		t.Fatalf("ready exits 2: %s", stderr)
	}
	blockers := conditionLines(stdout)
	named := func(match func(string) bool) bool { return slices.ContainsFunc(blockers, match) }

	evDir := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	if entries, _ := os.ReadDir(evDir); len(entries) > 0 {
		if entryCode, _, _ := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", root); entryCode != 0 {
			if code != 1 || !named(func(l string) bool { return strings.HasPrefix(l, "records may not precede entry (M3-DEC-1)") }) {
				t.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entryCode, code, stdout)
			}
			return code, stdout, nil
		}
	}
	src, err := os.ReadFile(filepath.Join(evDir, "DH-S-19.md"))
	if err != nil {
		if code != 1 || !named(func(l string) bool { return strings.Contains(l, "DH-S-19") }) {
			t.Errorf("no DH-S-19 record (%v): ready exit %d, want 1 naming the record\n%s", err, code, stdout)
		}
		return code, stdout, nil
	}

	unmet := m3S19Oracle(strings.ReplaceAll(string(src), "\r\n", "\n"))
	gateUnmet := false
	for _, u := range unmet {
		if !u.gate {
			continue
		}
		gateUnmet = true
		if !named(u.match) {
			t.Errorf("the oracle finds %s unmet; no ready blocker names it\n%s", u.what, stdout)
		}
	}
	if (code == 0) == gateUnmet {
		t.Errorf("ready exits %d but the oracle finds a gate condition unmet=%v %v\n%s", code, gateUnmet, unmet, stdout)
	}
	return code, stdout, unmet
}

// m3Condition is one DH-S-19 --built condition the oracle finds unmet: what it is,
// whether the gate owns it (else it is a record obligation of the plan the gate does
// not read), and how a ready blocker naming it is recognised.
type m3Condition struct {
	what  string
	gate  bool
	match func(string) bool
}

// m3S19Oracle reads a DH-S-19 record with the plan's Stage 2.12 conditions: steps
// 19.1..19.7 each with a commit SHA; the guarded DH-E-STORAGE-1 [Linux (WSL)] row
// passed with real-model evidence, environment, commit SHA and artifacts; the two
// impl.md manual checks with seen, operator, commit SHA and label manual; the owner
// default confirmed by someone and citing m3-unconfirmed-defaults; coverage recorded.
func m3S19Oracle(src string) []m3Condition {
	var out []m3Condition
	gate := func(what string, match func(string) bool) { out = append(out, m3Condition{what, true, match}) }
	contains := func(s string) func(string) bool { return func(l string) bool { return strings.Contains(l, s) } }

	steps := m3Table(src, "## Steps")
	for _, s := range []string{"19.1", "19.2", "19.3", "19.4", "19.5", "19.6", "19.7"} {
		i := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == s })
		if i < 0 || !oracleSHA.MatchString(steps[i]["commit"]) {
			gate("step "+s+" with a commit SHA", func(l string) bool {
				return strings.HasPrefix(l, "step "+s) && !strings.Contains(l, "manual check") || strings.Contains(l, "## Steps")
			})
		}
	}

	const storage = "DH-E-STORAGE-1"
	scen := m3Table(src, "## Scenarios")
	i := slices.IndexFunc(scen, func(r map[string]string) bool {
		return r["scenario"] == storage && r["variant"] == "Linux (WSL)" && r["venue"] == "guarded" && r["leg"] == "required"
	})
	if i < 0 {
		gate(storage+" [Linux (WSL)] guarded row", contains(storage))
	} else if r := scen[i]; r["result"] != "passed" || r["evidence"] != "real-model" || r["environment"] == "" || !oracleSHA.MatchString(r["commit"]) || r["artifacts"] == "" {
		what := storage + " [Linux (WSL)] passed with real-model evidence, environment, commit and artifacts"
		// Only a replay row, an open result or missing run evidence is a gate blocker;
		// another evidence kind on a passed row is a plan obligation the gate does not read.
		judged := r["result"] != "passed" || r["evidence"] == "replay" || r["environment"] == "" || !oracleSHA.MatchString(r["commit"]) || r["artifacts"] == ""
		out = append(out, m3Condition{what, judged, contains(storage)})
	}

	manual := m3Table(src, "## Manual checks register")
	for _, c := range []struct{ step, check string }{
		{"19.3", "the event stream opened with a valid cookie, the connection dropped and resumed with the last event id: no event missing or repeated"},
		{"19.2", "a state-changing request without the form token: the refusal"},
	} {
		i := slices.IndexFunc(manual, func(r map[string]string) bool { return r["step"] == c.step && r["check"] == c.check })
		if i < 0 || manual[i]["seen"] == "" || manual[i]["operator"] == "" || !oracleSHA.MatchString(manual[i]["commit"]) || manual[i]["label"] != "manual" {
			gate(fmt.Sprintf("manual check of step %s recorded", c.step), func(l string) bool {
				return strings.Contains(l, c.check) || strings.Contains(l, "## Manual checks register")
			})
		}
	}

	const def = "The six continuation failure codes"
	defaults := m3Table(src, "## Owner defaults")
	i = slices.IndexFunc(defaults, func(r map[string]string) bool { return r["default"] == def })
	if i < 0 || defaults[i]["confirmed"] == "" || defaults[i]["by"] == "" {
		gate("owner default "+def+" confirmed", func(l string) bool { return strings.Contains(l, def) || strings.Contains(l, "## Owner defaults") })
	}
	if !strings.Contains(m3Section(src, "## Owner defaults"), "m3-unconfirmed-defaults") {
		out = append(out, m3Condition{"the owner-defaults row citing m3-unconfirmed-defaults (M3-DOD-5)", false, nil})
	}
	if !m3CoverageRecorded.MatchString(src) {
		out = append(out, m3Condition{"coverage of the touched packages recorded (QG)", false, nil})
	}
	return out
}

// m3CoverageRecorded is a coverage figure in the record: "coverage" and a percentage
// on one line.
var m3CoverageRecorded = regexp.MustCompile(`(?i)coverage[^\n]*?\d+(?:\.\d+)?\s?%`)

// m3Section is the text under the first heading line starting with heading, up to the
// next heading; "" when there is none.
func m3Section(src, heading string) string {
	lines := strings.Split(src, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), heading) })
	if start < 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lines[start+1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			break
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// m3Table is the first table of the section under heading, one map per row keyed by
// the lower-cased header, each cell trimmed of spaces and backticks.
func m3Table(src, heading string) []map[string]string {
	var header []string
	var rows []map[string]string
	for _, l := range strings.Split(m3Section(src, heading), "\n") {
		tl := strings.TrimSpace(l)
		if !strings.HasPrefix(tl, "|") {
			if header != nil && tl != "" {
				break
			}
			continue
		}
		if strings.HasPrefix(strings.ReplaceAll(tl, " ", ""), "|---") {
			continue
		}
		c := strings.Split(strings.Trim(tl, "|"), "|")
		for i := range c {
			c[i] = strings.Trim(strings.TrimSpace(c[i]), "`")
		}
		if header == nil {
			header = c
			for i := range header {
				header[i] = strings.ToLower(header[i])
			}
			continue
		}
		r := map[string]string{}
		for i, h := range header {
			if i < len(c) {
				r[h] = c[i]
			}
		}
		rows = append(rows, r)
	}
	return rows
}

func m3Contains(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
