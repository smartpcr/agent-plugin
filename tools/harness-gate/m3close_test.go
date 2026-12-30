package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	t.Parallel()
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
	t.Parallel()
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
		// Stage 4.15: step 21.1's only proof is the manual Chromium check.
		{"manual_row", s21, 1, []string{"step 21.1: its only proof is a manual check", "M3-C-7"}},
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
	t.Parallel()
	for _, tree := range m3Trees {
		t.Run(tree, func(t *testing.T) { assertM3S19ReadyAgrees(t, m3EnteredTree(t, tree)) })
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"step without commit", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", "step 19.4"},
		{"storage replay", "| real-model | scratch home |", "| replay | scratch home |", "DH-E-STORAGE-1"},
		{"storage no-model", "| real-model | scratch home |", "| no-model | scratch home |", "DH-E-STORAGE-1"},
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
	if what := m3GuardedRowUnmet(scen, storage, "real-model"); what != "" {
		gate(what, contains(storage))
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
	i := slices.IndexFunc(defaults, func(r map[string]string) bool { return r["default"] == def })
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

// m3GuardedRowUnmet judges every guarded required [Linux (WSL)] row of id in a
// Scenarios table whose index evidence kind is evidence; "" when the condition holds.
// A replay row of a real-model scenario is recorded, never counted (M3-C-6), so it
// neither closes nor blocks the scenario; every other row must have passed with
// the given evidence, an environment, a commit SHA and artifacts, and at least one
// such row is owed.
func m3GuardedRowUnmet(scen []map[string]string, id, evidence string) string {
	var counted []map[string]string
	for _, r := range scen {
		if r["scenario"] != id || r["variant"] != "Linux (WSL)" || r["venue"] != "guarded" || r["leg"] != "required" {
			continue
		}
		if evidence == "real-model" && r["evidence"] == "replay" {
			continue
		}
		counted = append(counted, r)
	}
	what := id + " [Linux (WSL)] passed with " + evidence + " evidence, environment, commit and artifacts"
	if len(counted) == 0 {
		return what
	}
	for _, r := range counted {
		if r["result"] != "passed" || r["evidence"] != evidence || r["environment"] == "" || !oracleSHA.MatchString(r["commit"]) || r["artifacts"] == "" {
			return what
		}
	}
	return ""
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

// m3S20Cmd is `<sub> --story harness:DSH-M3 --stage DH-S-20 --built --root root`.
func m3S20Cmd(t *testing.T, root, sub string) (int, string, string) {
	t.Helper()
	return runClosureGate(t, sub, "--story", "harness:DSH-M3", "--stage", "DH-S-20", "--built", "--root", root)
}

// m3Edit replaces the one occurrence of old in the M3 record of stage under root.
func m3Edit(t *testing.T, root, stage, old, new string) {
	t.Helper()
	rec := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", stage+".md")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	if n := strings.Count(src, old); n != 1 {
		t.Fatalf("%s holds %d %q, want 1", rec, n, old)
	}
	if err := os.WriteFile(rec, []byte(strings.Replace(src, old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Stage 3.14 step 4 over the ready_s20 fixture (a complete DH-S-20 record after a
// built DH-S-19, entered over the closed M2 tree): ready exits 0 while the status line
// reads open, close refuses not-yet-closed, and once the status line alone reads
// "closed at <sha>" close exits 0.
func TestM3S20CloseProtocol(t *testing.T) {
	root := m3EnteredTree(t, "ready_s20")
	if code, stdout, stderr := m3S20Cmd(t, root, "ready"); code != 0 || !m3Contains(stdout, []string{": ready;", "it reads open"}) {
		t.Fatalf("ready over ready_s20: exit %d, want 0\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	if code, stdout, _ := m3S20Cmd(t, root, "close"); code != 1 || !strings.Contains(stdout, "REFUSED "+closure.NotYetClosed) {
		t.Errorf("close while the status line reads open: exit %d, want 1 refusing %s\n%s", code, closure.NotYetClosed, stdout)
	}
	m3Edit(t, root, "DH-S-20", "Closure status: open\n", "Closure status: closed at 0123abcd\n")
	if code, stdout, _ := m3S20Cmd(t, root, "close"); code != 0 || !strings.Contains(stdout, `: closed; every ready condition holds and the status line reads "closed at 0123abcd"`) {
		t.Errorf("close after the status line reads closed: exit %d, want 0\n%s", code, stdout)
	}
}

// Scenario "Built check over the live record" (Stage 3.14), its "otherwise" half over
// fixtures: with each condition broken alone, ready --built exits 1 with one blocker
// naming it -- a step without its commit or row, an owner default not citing
// m3-unconfirmed-defaults (M3-DOD-5), coverage missing or below 85% (QG), the gallery
// walk unrecorded, DH-S-19 not built (tech-spec sec. 3.1 table (b)) and the M3 entry
// unmet (M3-DEC-1).
func TestM3S20ReadyNamesEachBlocker(t *testing.T) {
	t.Parallel()
	const cov = "Coverage: ui/shell 88.1%, ui/kit 90.4%, ui/gallery 86.0%, host/inventory 85.2% (go test -cover; fixture)\n"
	for _, tc := range []struct{ name, stage, old, new, want string }{
		{"step without commit", "DH-S-20", "| 20.7 | DH-D-UICORE-5 | 0a1b2c3 |", "| 20.7 | DH-D-UICORE-5 |  |", "step 20.7"},
		{"step row deleted", "DH-S-20", "| 20.15 | DH-D-UIKIT-10 | 0a1b2c3 | gallery goldens; single-CSP-writer check |\n", "", "step 20.15 has no row"},
		{"default not cited", "DH-S-20", "| Phones best effort | impl.md sec. 9.1; m3-unconfirmed-defaults |", "| Phones best effort | impl.md sec. 9.1 |",
			`owner default "Phones best effort" does not cite m3-unconfirmed-defaults`},
		{"coverage below the floor", "DH-S-20", "ui/gallery 86.0%", "ui/gallery 80.0%", "coverage 80.0% is below 85%"},
		{"no coverage", "DH-S-20", cov, "", "no coverage recorded"},
		{"gallery walk unseen", "DH-S-20", "| seen as described per browser below |", "|  |", "20.15"},
		{"DH-S-19 not built", "DH-S-19", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |",
			"DH-S-19 is not built (harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built; tech-spec sec. 3.1 table (b)): step 19.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "ready_s20")
			m3Edit(t, root, tc.stage, tc.old, tc.new)
			code, stdout, _ := m3S20Cmd(t, root, "ready")
			if b := conditionLines(stdout); code != 1 || len(b) != 1 || !strings.Contains(b[0], tc.want) {
				t.Errorf("exit %d, want 1 with one blocker naming %q\n%s", code, tc.want, stdout)
			}
			assertM3S20ReadyAgrees(t, root)
		})
	}
	t.Run("intact", func(t *testing.T) {
		if code, stdout := assertM3S20ReadyAgrees(t, m3EnteredTree(t, "ready_s20")); code != 0 {
			t.Errorf("ready_s20 intact: exit %d, want 0\n%s", code, stdout)
		}
	})
	t.Run("DH-S-19 record absent", func(t *testing.T) {
		root := m3EnteredTree(t, "ready_s20")
		if err := os.Remove(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-19.md")); err != nil {
			t.Fatal(err)
		}
		assertM3S20ReadyAgrees(t, root)
		for _, sub := range []string{"ready", "close"} {
			code, stdout, _ := m3S20Cmd(t, root, sub)
			if code != 1 || !m3Contains(stdout, []string{"DH-S-19 is not built", "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-19.md"}) {
				t.Errorf("%s: exit %d, want 1 naming the absent DH-S-19 record\n%s", sub, code, stdout)
			}
		}
	})
	t.Run("M3 entry unmet", func(t *testing.T) {
		root := closureTree(t, filepath.Join("testdata", "entry", "m3", "m2_open"))
		if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join("testdata", "closure", "m3", "ready_s20", "docs"))); err != nil {
			t.Fatal(err)
		}
		for sub, want := range map[string]string{"ready": "NOT READY", "close": "REFUSED entry-unmet"} {
			code, stdout, _ := m3S20Cmd(t, root, sub)
			if code != 1 || !m3Contains(stdout, []string{want, "records may not precede entry (M3-DEC-1)"}) {
				t.Errorf("%s: exit %d, want 1 naming M3-DEC-1\n%s", sub, code, stdout)
			}
		}
		assertM3S20ReadyAgrees(t, root)
	})
}

// Scenario "Built check over the live record" (Stage 3.14; proof: golden over the
// committed live record and index, state-relative). Whatever the committed state,
// `ready --story harness:DSH-M3 --stage DH-S-20 --built` on the repository agrees with
// it: no M3 record yet, exit 1 naming the DH-S-20 record; records before the M3 entry
// passes, exit 1 naming M3-DEC-1; and whenever ready exits 0, the record holds what
// the gate does not read (m3S20RecordOracle: the per-browser gallery walk, TC-26m,
// M3-C-7; held-open H-9 and H-22).
func TestM3ReadyBuiltLiveRecordS20(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	code, stdout, stderr := m3S20Cmd(t, root, "ready")
	t.Logf("live ready DH-S-20 --built (exit %d):\n%s", code, stdout)
	if code == 2 {
		t.Fatalf("ready exits 2: %s", stderr)
	}
	evDir := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	if entries, _ := os.ReadDir(evDir); len(entries) == 0 {
		if code != 1 || !strings.Contains(stdout, "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-20.md") {
			t.Errorf("no M3 record: ready exit %d, want 1 naming the DH-S-20 record\n%s", code, stdout)
		}
		return
	}
	if entryCode, _, _ := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", root); entryCode != 0 {
		if code != 1 || !strings.Contains(stdout, "records may not precede entry (M3-DEC-1)") {
			t.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entryCode, code, stdout)
		}
		return
	}
	if code, _ = assertM3S20ReadyAgrees(t, root); code != 0 {
		return
	}
	src, err := os.ReadFile(filepath.Join(evDir, "DH-S-20.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range m3S20RecordOracle(strings.ReplaceAll(string(src), "\r\n", "\n")) {
		t.Errorf("ready exits 0 but the live DH-S-20 record leaves %s unmet", u)
	}
}

// assertM3S20ReadyAgrees runs `ready --story harness:DSH-M3 --stage DH-S-20 --built`
// on root and checks it against the files under root without the closure package:
// no M3 record, exit 1 naming the DH-S-20 record; records while the M3 entry is unmet,
// exit 1 naming M3-DEC-1; otherwise exit 0 if and only if m3S20GateOracle finds every
// condition met, with each unmet condition named by a blocker. It returns the exit
// code and stdout.
func assertM3S20ReadyAgrees(t *testing.T, root string) (int, string) {
	t.Helper()
	code, stdout, stderr := m3S20Cmd(t, root, "ready")
	if code == 2 {
		t.Fatalf("ready exits 2: %s", stderr)
	}
	blockers := conditionLines(stdout)
	evDir := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	if entries, _ := os.ReadDir(evDir); len(entries) > 0 {
		if entryCode, _, _ := runClosureGate(t, "entry", "--story", "harness:DSH-M3", "--root", root); entryCode != 0 {
			if code != 1 || !slices.ContainsFunc(blockers, func(l string) bool { return strings.HasPrefix(l, "records may not precede entry (M3-DEC-1)") }) {
				t.Errorf("M3 records exist while the M3 entry exits %d: ready exit %d, want 1 naming M3-DEC-1\n%s", entryCode, code, stdout)
			}
			return code, stdout
		}
	}
	read := func(stage string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(evDir, stage+".md"))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err == nil
	}
	s20, ok := read("DH-S-20")
	if !ok {
		if code != 1 || !strings.Contains(stdout, "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-20.md") {
			t.Errorf("no DH-S-20 record: ready exit %d, want 1 naming the record\n%s", code, stdout)
		}
		return code, stdout
	}
	s19, s19ok := read("DH-S-19")
	unmet := m3S20GateOracle(s20, s19, s19ok)
	for _, u := range unmet {
		if !slices.ContainsFunc(blockers, u.match) {
			t.Errorf("the oracle finds %s unmet; no ready blocker names it\n%s", u.what, stdout)
		}
	}
	if (code == 0) == (len(unmet) > 0) {
		t.Errorf("ready exits %d but the oracle finds %d condition(s) unmet %v\n%s", code, len(unmet), unmet, stdout)
	}
	return code, stdout
}

// m3S20Defaults are the impl.md sec. 9.1 owner defaults DH-S-20 confirms.
var m3S20Defaults = []string{"On-screen name `dsh` with a neutral mark", "Phones best effort", "F-5 import-map hash sources"}

// m3S20GateOracle reads a DH-S-20 record with Stage 3.14's conditions: steps
// 20.1..20.15 each with a commit SHA; the 20.15 gallery walk in the register with
// seen, operator, commit SHA and label manual; the three owner defaults confirmed by
// someone, each citing m3-unconfirmed-defaults (M3-DOD-5); a coverage figure, every
// one at least 85% (QG); no guarded scenario row unpassed; and DH-S-19 built (its
// record present and m3S19Oracle's gate conditions, coverage and citation met;
// tech-spec sec. 3.1 table (b)).
func m3S20GateOracle(s20, s19 string, s19ok bool) []m3Condition {
	var out []m3Condition
	add := func(what string, match func(string) bool) { out = append(out, m3Condition{what, true, match}) }
	norm := func(s string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "")), " "))
	}

	steps := m3Table(s20, "## Steps")
	for i := 1; i <= 15; i++ {
		s := fmt.Sprintf("20.%d", i)
		j := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == s })
		if j < 0 || !oracleSHA.MatchString(steps[j]["commit"]) {
			add("step "+s+" with a commit SHA", func(l string) bool {
				return strings.HasPrefix(l, "step "+s+" ") || strings.HasPrefix(l, "step "+s+":") || strings.Contains(l, "## Steps")
			})
		}
	}

	const check = "the gallery in a Chromium-family browser, Firefox and Safari: each widget by keyboard alone, language and scheme switched, what was seen per browser"
	manual := m3Table(s20, "## Manual checks register")
	j := slices.IndexFunc(manual, func(r map[string]string) bool { return r["step"] == "20.15" && norm(r["check"]) == norm(check) })
	if j < 0 || manual[j]["seen"] == "" || manual[j]["operator"] == "" || !oracleSHA.MatchString(manual[j]["commit"]) || manual[j]["label"] != "manual" {
		add("the 20.15 gallery walk recorded", func(l string) bool {
			return strings.Contains(l, check) || strings.Contains(l, "## Manual checks register")
		})
	}

	for _, c := range m3DefaultsCited(s20, m3S20Defaults, true) {
		add(c.what, c.match)
	}
	for _, c := range m3CoverageFloor(s20) {
		add(c.what, c.match)
	}

	for _, r := range m3Table(s20, "## Scenarios") {
		if strings.EqualFold(r["venue"], "guarded") && r["result"] != "passed" {
			id := r["scenario"]
			add("guarded row "+id+" passed", func(l string) bool { return strings.Contains(l, id) })
		}
	}

	s19Built := s19ok
	if s19ok {
		for _, u := range m3S19Oracle(s19) {
			s19Built = s19Built && !u.gate
		}
		s19Built = s19Built && len(m3DefaultsCited(s19, []string{"The six continuation failure codes"}, false)) == 0 && len(m3CoverageFloor(s19)) == 0
	}
	if !s19Built {
		add("DH-S-19 built", func(l string) bool { return strings.HasPrefix(l, "DH-S-19 is not built") })
	}
	return out
}

// m3DefaultsCited are the unmet owner-default conditions of src's "## Owner defaults"
// table: each of defaults present and, with confirm, confirmed by someone; each
// present row citing m3-unconfirmed-defaults in some cell (M3-DOD-5).
func m3DefaultsCited(src string, defaults []string, confirm bool) []m3Condition {
	var out []m3Condition
	norm := func(s string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "")), " "))
	}
	rows := m3Table(src, "## Owner defaults")
	for _, d := range defaults {
		i := slices.IndexFunc(rows, func(r map[string]string) bool { return norm(r["default"]) == norm(d) })
		if i < 0 || confirm && (rows[i]["confirmed"] == "" || rows[i]["by"] == "") {
			out = append(out, m3Condition{"owner default " + d + " confirmed", true, func(l string) bool {
				return strings.Contains(norm(l), norm(d)) || strings.Contains(l, "## Owner defaults")
			}})
			continue
		}
		if !slices.ContainsFunc(slices.Collect(maps.Values(rows[i])), func(v string) bool { return strings.Contains(v, "m3-unconfirmed-defaults") }) {
			out = append(out, m3Condition{"owner default " + d + " citing m3-unconfirmed-defaults", true, func(l string) bool {
				return strings.Contains(norm(l), norm(d)) && strings.Contains(l, "does not cite m3-unconfirmed-defaults")
			}})
		}
	}
	return out
}

// m3CoverageFloor are the unmet coverage conditions of src (QG): at least one figure
// on a "Coverage:" line outside code fences and tables, every figure at least 85%.
func m3CoverageFloor(src string) []m3Condition {
	var out []m3Condition
	figures, inFence := 0, false
	for _, l := range strings.Split(src, "\n") {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "```") {
			inFence = !inFence
			continue
		}
		v, ok := strings.CutPrefix(tl, "Coverage:")
		if inFence || !ok {
			continue
		}
		for _, m := range regexp.MustCompile(`(\d+(?:\.\d+)?)\s?%`).FindAllStringSubmatch(v, -1) {
			figures++
			if f, _ := strconv.ParseFloat(m[1], 64); f < 85 {
				fig := m[1]
				out = append(out, m3Condition{"coverage " + fig + "% at least 85%", true, func(l string) bool { return strings.HasPrefix(l, "coverage "+fig+"% is below") }})
			}
		}
	}
	if figures == 0 {
		out = append(out, m3Condition{"a coverage figure recorded", true, func(l string) bool { return strings.HasPrefix(l, "no coverage recorded") }})
	}
	return out
}

// The record oracle over ready_s20 and over damaged copies of it, so the live check
// is not vacuous while the repository holds no M3 record.
func TestM3S20RecordOracleOverFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "closure", "m3", "ready_s20", "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-20.md"))
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	if u := m3S20RecordOracle(src); len(u) != 0 {
		t.Fatalf("ready_s20: oracle finds %q unmet", u)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"chromium passed", "| 131.0.6778.85 | `manual` |", "| 131.0.6778.85 | passed |", "Chromium"},
		{"chromium without version", "| 131.0.6778.85 |", "|  |", "Chromium"},
		{"chromium seen cleared", "| every widget operated by keyboard alone in en, zh, light and dark |", "|  |", "Chromium"},
		{"firefox seen cleared", "| the written checklist walked |", "|  |", "Firefox"},
		{"firefox row absent", "| Firefox | 133.0 | `manual` | the written checklist walked |\n", "", "Firefox"},
		{"safari without reason", "| no macOS machine (macos-return-stage) |", "|  |", "Safari"},
		{"safari passed", "| Safari |  | `not run` |", "| Safari |  | passed |", "Safari"},
		{"H-22 not listed", "| H-22 | 20.11 | open until step 43.2 |\n", "", "H-22"},
	} {
		broken := strings.Replace(src, tc.old, tc.new, 1)
		if broken == src {
			t.Fatalf("%s: fixture lacks %q", tc.name, tc.old)
		}
		if u := m3S20RecordOracle(broken); !slices.ContainsFunc(u, func(s string) bool { return strings.Contains(s, tc.want) }) {
			t.Errorf("%s: oracle finds %q unmet, want one naming %q", tc.name, u, tc.want)
		}
	}
}

// m3S20RecordOracle names what a DH-S-20 record owes beyond the gate (Stage 3.14
// steps 2 and 3): under "### Manual checks", a Chromium-family row labelled manual
// with its version, a Firefox row labelled manual and a Safari row labelled not run
// with its reason, none reading passed (TC-26m; M3-C-7); and the held-open rows H-9
// and H-22 under "### Open items".
func m3S20RecordOracle(src string) []string {
	var out []string
	walk := m3Table(src, "### Manual checks")
	row := func(browser string) map[string]string {
		i := slices.IndexFunc(walk, func(r map[string]string) bool { return strings.Contains(strings.ToLower(r["browser"]), browser) })
		if i < 0 {
			return nil
		}
		return walk[i]
	}
	if r := row("chrom"); r == nil || r["label"] != "manual" || r["version"] == "" || r["seen"] == "" {
		out = append(out, "a Chromium manual row with the browser's name, version and what was seen")
	}
	if r := row("firefox"); r == nil || r["label"] != "manual" || r["seen"] == "" {
		out = append(out, "a Firefox manual row with what was seen")
	}
	if r := row("safari"); r == nil || r["label"] != "not run" || r["seen"] == "" {
		out = append(out, "a Safari not run row with its reason")
	}
	for _, r := range walk {
		if strings.Contains(strings.ToLower(r["label"]+" "+r["seen"]), "passed") {
			out = append(out, fmt.Sprintf("no walk row reading passed (M3-C-7): %s reads passed", r["browser"]))
		}
	}
	open := m3Section(src, "### Open items")
	for _, h := range []string{"H-9", "H-22"} {
		if !regexp.MustCompile(`\|\s*` + h + `\s*\|`).MatchString(open) {
			out = append(out, "held-open row "+h)
		}
	}
	return out
}
