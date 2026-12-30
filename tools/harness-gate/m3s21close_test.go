package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The 21.13 guarded rows of the ready_s21 DH-S-21 record, and a replay row of
// DH-E-HUMAN-2 with its own run evidence.
const (
	m3S21Human2       = "| DH-E-HUMAN-2 | Linux (WSL) | guarded | required | real-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |\n"
	m3S21Human2Replay = "| DH-E-HUMAN-2 | Linux (WSL) | guarded | required | replay | scratch home | 0a1b2c3 | passed | runs/DH-S-21-replay-0a1b2c3.txt |\n"
	m3S21Boot2        = "| DH-E-BOOT-2 | Linux (WSL) | guarded | required | no-model | scratch home | 0a1b2c3 | passed | runs/DH-S-21-guarded-0a1b2c3.txt |\n"
)

// m3S21Cmd is `<sub> --story harness:DSH-M3 --stage DH-S-21 --built --root root`.
func m3S21Cmd(t *testing.T, root, sub string) (int, string, string) {
	t.Helper()
	return runClosureGate(t, sub, "--story", "harness:DSH-M3", "--stage", "DH-S-21", "--built", "--root", root)
}

// Stage 4.15 step 5 over the ready_s21 fixture (a complete DH-S-21 record after built
// DH-S-19 and DH-S-20 records, entered over the closed M2 tree): ready exits 0 while
// the status line reads open, close refuses not-yet-closed, and once the status line
// alone reads "closed at <sha>" close exits 0.
func TestM3S21CloseProtocol(t *testing.T) {
	t.Parallel()
	root := m3EnteredTree(t, "ready_s21")
	if code, stdout, stderr := m3S21Cmd(t, root, "ready"); code != 0 || !m3Contains(stdout, []string{": ready;", "it reads open"}) {
		t.Fatalf("ready over ready_s21: exit %d, want 0\nstdout:\n%sstderr:\n%s", code, stdout, stderr)
	}
	if code, stdout, _ := m3S21Cmd(t, root, "close"); code != 1 || !strings.Contains(stdout, "REFUSED "+closure.NotYetClosed) {
		t.Errorf("close while the status line reads open: exit %d, want 1 refusing %s\n%s", code, closure.NotYetClosed, stdout)
	}
	m3Edit(t, root, "DH-S-21", "Closure status: open\n", "Closure status: closed at 0123abcd\n")
	if code, stdout, _ := m3S21Cmd(t, root, "close"); code != 0 || !strings.Contains(stdout, `: closed; every ready condition holds and the status line reads "closed at 0123abcd"`) {
		t.Errorf("close after the status line reads closed: exit %d, want 0\n%s", code, stdout)
	}
}

// Scenario "Built check over the live record" (Stage 4.15), its "otherwise" half over
// fixtures: with each condition broken alone, ready --built exits 1 with one blocker
// naming it -- a step without its commit or row, or proved by a manual check only
// (M3-C-7), coverage missing or below 85% (QG), a manual check unrecorded, a 21.13 row
// replayed or not run, the open list missing, short, duplicated or naming the wrong
// closing step (impl.md DH-S-21 "Exit evidence"), and DH-S-20 (or, through it, DH-S-19)
// not built (impl.md DH-S-21 "Entry").
func TestM3S21ReadyNamesEachBlocker(t *testing.T) {
	t.Parallel()
	const cov = "Coverage: ui/render 91.2%, ui/chat 87.5%, ui/conversation 86.3%, ui/sidebar 88.0%, app/web 85.4%, testkit/web 86.9% (go test -cover; fixture)\n"
	for _, tc := range []struct {
		name, stage, old, new string
		want                  []string
	}{
		{"step without commit", "DH-S-21", "| 21.5 | DH-D-UICONV-3 | 0a1b2c3 |", "| 21.5 | DH-D-UICONV-3 |  |", []string{"step 21.5 (DH-D-UICONV-3): no commit SHA recorded"}},
		{"step row deleted", "DH-S-21", "| 21.10 | DH-D-WEBAPP-2 | 0a1b2c3 |  |\n", "", []string{"step 21.10 has no row"}},
		{"step proved by a manual check only", "DH-S-21", "| 21.1 | DH-D-UICONV-2 | 0a1b2c3 |", "| 21.1 | DH-D-UICONV-2 | manual |",
			[]string{"step 21.1 (DH-D-UICONV-2): its only proof is a manual check", "M3-C-7"}},
		{"coverage below the floor", "DH-S-21", "app/web 85.4%", "app/web 84.9%", []string{"coverage 84.9% is below 85%"}},
		{"no coverage", "DH-S-21", cov, "", []string{"no coverage recorded"}},
		{"script-tag check unrecorded", "DH-S-21", "| 21.1 | a script tag pasted as a prompt: it is inert | seen as described | operator | 0a1b2c3 | `manual` |\n", "",
			[]string{`step 21.1: manual check "a script tag pasted as a prompt: it is inert" has no row`}},
		{"real-model check unseen", "DH-S-21", "what the page showed | seen as described |", "what the page showed |  |", []string{"manual check of step 21.7", "no seen recorded"}},
		{"HUMAN-2 replayed only", "DH-S-21", "| required | real-model | scratch home |", "| required | replay | scratch home |",
			[]string{"DH-E-HUMAN-2: replay evidence cannot close a real-model row (M3-C-6)"}},
		{"BOOT-2 not run", "DH-S-21", "| no-model | scratch home | 0a1b2c3 | passed |", "| no-model | scratch home |  | not run (lane down) |",
			[]string{"DH-E-BOOT-2", "not run counts as open"}},
		{"HUMAN-2 no-model", "DH-S-21", "| required | real-model | scratch home |", "| required | no-model | scratch home |",
			[]string{"DH-E-HUMAN-2 [Linux (WSL)]", `evidence "no-model"`, "gives it real-model evidence"}},
		{"HUMAN-2 evidence unrecorded", "DH-S-21", "| required | real-model | scratch home |", "| required |  | scratch home |",
			[]string{"DH-E-HUMAN-2 [Linux (WSL)]", "no evidence kind recorded", "real-model"}},
		{"BOOT-2 real-model", "DH-S-21", "| no-model | scratch home | 0a1b2c3 | passed |", "| real-model | scratch home | 0a1b2c3 | passed |",
			[]string{"DH-E-BOOT-2 [Linux (WSL)]", `evidence "real-model"`, "gives it no-model evidence"}},
		{"BOOT-2 replay", "DH-S-21", "| no-model | scratch home | 0a1b2c3 | passed |", "| replay | scratch home | 0a1b2c3 | passed |",
			[]string{"DH-E-BOOT-2 [Linux (WSL)]", `evidence "replay"`, "gives it no-model evidence"}},
		{"BOOT-2 replay row beside its no-model row", "DH-S-21", m3S21Boot2,
			strings.Replace(m3S21Boot2, "| no-model |", "| replay |", 1) + m3S21Boot2, []string{"DH-E-BOOT-2 [Linux (WSL)]", `evidence "replay"`, "gives it no-model evidence"}},
		{"open list section absent", "DH-S-21", "## Open list\n", "## Open items\n", []string{`no "## Open list" section`}},
		{"open list item missing", "DH-S-21", "| H-22 | 43.2 | open |\n", "", []string{"held-open item H-22 has no row in ## Open list; it closes at step 43.2"}},
		{"open list wrong closing step", "DH-S-21", "| H-6 | 25.8 |", "| H-6 | 26.1 |", []string{`held-open item H-6: closing step "26.1", impl.md sec. 10.3 gives step 25.8`}},
		{"open list item twice", "DH-S-21", "| H-10 | 29.7 | open |\n", "| H-10 | 29.7 | open |\n| H-10 | step 29.7 | open |\n", []string{"held-open item H-10 is listed 2 times"}},
		{"open list without a state column", "DH-S-21", "| Item | Closing step | State |", "| Item | Closing step | Status |", []string{`## Open list has no "state" column`}},
		{"open list state empty", "DH-S-21", "| H-3 | 23.13 | open |", "| H-3 | 23.13 |  |", []string{`held-open item H-3: state ""`, "still open"}},
		{"open list item marked closed", "DH-S-21", "| H-9 | 34.8 | open |", "| H-9 | 34.8 | closed |", []string{`held-open item H-9: state "closed"`, "until step 34.8"}},
		{"DH-S-20 not built", "DH-S-20", "| 20.7 | DH-D-UICORE-5 | 0a1b2c3 |", "| 20.7 | DH-D-UICORE-5 |  |",
			[]string{"DH-S-20 is not built (harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built; tech-spec sec. 3.1 table (b)): step 20.7"}},
		{"DH-S-19 not built", "DH-S-19", "| 19.4 |  | 0a1b2c3 |", "| 19.4 |  |  |", []string{"DH-S-20 is not built", "DH-S-19 is not built", "step 19.4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "ready_s21")
			m3Edit(t, root, tc.stage, tc.old, tc.new)
			code, stdout := assertM3S21ReadyAgrees(t, root)
			if b := conditionLines(stdout); code != 1 || len(b) != 1 || !m3Contains(b[0], tc.want) {
				t.Errorf("exit %d, want 1 with one blocker naming %q\n%s", code, tc.want, stdout)
			}
		})
	}
	for _, tc := range []struct{ name, old, new string }{
		{"a closing step may carry its step prefix", "| H-8 | 41.10 |", "| H-8 | step 41.10 |"},
		{"a state may carry a note", "| H-10 | 29.7 | open |", "| H-10 | 29.7 | open (held to 29.7) |"},
		// A replay row of real-model HUMAN-2 is recorded, never counted (M3-C-6): the
		// real-model row closes the scenario whichever row comes first.
		{"a HUMAN-2 replay row before the real-model row", m3S21Human2, m3S21Human2Replay + m3S21Human2},
		{"a HUMAN-2 replay row after the real-model row", m3S21Human2, m3S21Human2 + m3S21Human2Replay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "ready_s21")
			m3Edit(t, root, "DH-S-21", tc.old, tc.new)
			if code, stdout := assertM3S21ReadyAgrees(t, root); code != 0 {
				t.Errorf("exit %d, want 0\n%s", code, stdout)
			}
		})
	}
	t.Run("M3 entry unmet", func(t *testing.T) {
		root := closureTree(t, filepath.Join("testdata", "entry", "m3", "m2_open"))
		if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join("testdata", "closure", "m3", "ready_s21", "docs"))); err != nil {
			t.Fatal(err)
		}
		for sub, want := range map[string]string{"ready": "NOT READY", "close": "REFUSED entry-unmet"} {
			code, stdout, _ := m3S21Cmd(t, root, sub)
			if code != 1 || !m3Contains(stdout, []string{want, "records may not precede entry (M3-DEC-1)"}) {
				t.Errorf("%s: exit %d, want 1 naming M3-DEC-1\n%s", sub, code, stdout)
			}
		}
	})
}

// Scenario "Built check over the live record" (Stage 4.15; proof: golden over the
// committed live record and index, state-relative). Whatever the committed state,
// `ready --story harness:DSH-M3 --stage DH-S-21 --built` on the repository agrees with
// m3S21GateOracle (assertM3S21ReadyAgrees), and whenever ready exits 0 the record also
// holds what the gate does not read: the authored-not-run rows DH-E-UICONV-2, -4 and
// -5, the 21.13 cleanup evidence and the TC-11g corpus.
func TestM3ReadyBuiltLiveRecordS21(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	code, stdout := assertM3S21ReadyAgrees(t, root)
	t.Logf("live ready DH-S-21 --built (exit %d):\n%s", code, stdout)
	if code != 0 {
		return
	}
	src, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-21.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range m3S21RecordOracle(strings.ReplaceAll(string(src), "\r\n", "\n")) {
		t.Errorf("ready exits 0 but the live DH-S-21 record leaves %s unmet", u)
	}
}

// The oracles over every M3 fixture tree, so the live check is not vacuous while the
// repository holds no M3 record; the damaged copies of ready_s21 run through
// assertM3S21ReadyAgrees in TestM3S21ReadyNamesEachBlocker.
func TestM3S21OracleOverFixtures(t *testing.T) {
	t.Parallel()
	for _, tree := range append([]string{"ready_s21"}, m3Trees...) {
		t.Run(tree, func(t *testing.T) { assertM3S21ReadyAgrees(t, m3EnteredTree(t, tree)) })
	}
	b, err := os.ReadFile(filepath.Join("testdata", "closure", "m3", "ready_s21", "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-21.md"))
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	if u := m3S21RecordOracle(src); len(u) != 0 {
		t.Fatalf("ready_s21: record oracle finds %q unmet", u)
	}
	for _, tc := range []struct{ old, want string }{
		{"| DH-E-UICONV-4 | DH-S-39 | `not run` (authored, run later) |\n", "DH-E-UICONV-4"},
		{"Cleanup evidence: scratch home before the run empty; after cleanup empty (fixture).\n", "cleanup evidence"},
		{"sanitizer corpus (TC-11g)", "TC-11g"},
	} {
		if u := m3S21RecordOracle(strings.Replace(src, tc.old, "", 1)); len(u) != 1 || !strings.Contains(u[0], tc.want) {
			t.Errorf("without %q the record oracle finds %q unmet, want one naming %q", tc.old, u, tc.want)
		}
	}
}

// assertM3S21ReadyAgrees runs `ready --story harness:DSH-M3 --stage DH-S-21 --built`
// on root and checks it against the files under root without the closure package:
// records while the M3 entry is unmet, exit 1 naming M3-DEC-1; no DH-S-21 record,
// exit 1 naming it; otherwise exit 0 if and only if m3S21GateOracle finds every
// condition met, with each unmet condition named by a blocker. It returns the exit
// code and stdout.
func assertM3S21ReadyAgrees(t *testing.T, root string) (int, string) {
	t.Helper()
	code, stdout, stderr := m3S21Cmd(t, root, "ready")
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
	s21, ok := read("DH-S-21")
	if !ok {
		if code != 1 || !strings.Contains(stdout, "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-21.md") {
			t.Errorf("no DH-S-21 record: ready exit %d, want 1 naming the record\n%s", code, stdout)
		}
		return code, stdout
	}
	s20, s20ok := read("DH-S-20")
	s19, s19ok := read("DH-S-19")
	unmet := m3S21GateOracle(s21, s20, s19, s20ok, s19ok)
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

// m3S21HeldOpen are the impl.md sec. 10.3 held-open items the DH-S-21 open list
// publishes (H-7 is withdrawn), each with its closing step.
var m3S21HeldOpen = [][2]string{
	{"H-1", "30.7"}, {"H-2", "23.13"}, {"H-3", "23.13"}, {"H-4", "30.7"}, {"H-5", "23.13"}, {"H-6", "25.8"},
	{"H-8", "41.10"}, {"H-9", "34.8"}, {"H-10", "29.7"}, {"H-22", "43.2"},
}

// m3S21GateOracle reads a DH-S-21 record with Stage 4.15's conditions: steps
// 21.1..21.13 each with a commit SHA (a manual check is no commit, M3-C-7); the two
// impl.md manual checks with seen, operator, commit SHA and label manual; the 21.13
// guarded rows DH-E-HUMAN-2 passed with real-model and DH-E-BOOT-2 passed with
// no-model evidence, each with environment, commit SHA and artifacts; no other guarded
// row unpassed; coverage at least 85% (QG); the open list naming each held-open item
// once with its closing step and state open; and DH-S-20 built (m3S20GateOracle).
func m3S21GateOracle(s21, s20, s19 string, s20ok, s19ok bool) []m3Condition {
	var out []m3Condition
	add := func(what string, match func(string) bool) { out = append(out, m3Condition{what, true, match}) }
	contains := func(s string) func(string) bool { return func(l string) bool { return strings.Contains(l, s) } }

	steps := m3Table(s21, "## Steps")
	for i := 1; i <= 13; i++ {
		s := fmt.Sprintf("21.%d", i)
		j := slices.IndexFunc(steps, func(r map[string]string) bool { return r["step"] == s })
		if j < 0 || !oracleSHA.MatchString(steps[j]["commit"]) {
			add("step "+s+" with a commit SHA", func(l string) bool {
				return strings.HasPrefix(l, "step "+s+" ") || strings.HasPrefix(l, "step "+s+":") || strings.Contains(l, "## Steps")
			})
		}
	}

	manual := m3Table(s21, "## Manual checks register")
	for _, c := range []struct{ step, check string }{
		{"21.7", "against the real model: a prompt sent, one tool call approved, one rejected, a directory granted for the session, a reload mid-stream: what the page showed"},
		{"21.1", "a script tag pasted as a prompt: it is inert"},
	} {
		j := slices.IndexFunc(manual, func(r map[string]string) bool { return r["step"] == c.step && r["check"] == c.check })
		if j < 0 || manual[j]["seen"] == "" || manual[j]["operator"] == "" || !oracleSHA.MatchString(manual[j]["commit"]) || manual[j]["label"] != "manual" {
			add("manual check of step "+c.step+" recorded", func(l string) bool {
				return strings.Contains(l, c.check) || strings.Contains(l, "manual check of step "+c.step) || strings.Contains(l, "## Manual checks register")
			})
		}
	}

	scen := m3Table(s21, "## Scenarios")
	for _, g := range []struct{ id, evidence string }{{"DH-E-HUMAN-2", "real-model"}, {"DH-E-BOOT-2", "no-model"}} {
		if what := m3GuardedRowUnmet(scen, g.id, g.evidence); what != "" {
			add(what, contains(g.id))
		}
	}
	for _, r := range scen {
		if id := r["scenario"]; strings.EqualFold(r["venue"], "guarded") && r["result"] != "passed" && id != "DH-E-HUMAN-2" && id != "DH-E-BOOT-2" {
			add("guarded row "+id+" passed", contains(id))
		}
	}

	for _, c := range m3CoverageFloor(s21) {
		add(c.what, c.match)
	}

	if !strings.Contains(s21, "\n## Open list") {
		add("the ## Open list section", contains(`no "## Open list" section`))
	} else {
		held := m3Table(s21, "## Open list")
		cols := []string{"item", "closing step", "state"}
		if len(held) > 0 {
			for _, c := range cols {
				if _, ok := held[0][c]; !ok {
					add("the open list "+c+" column", contains(`## Open list has no "`+c+`" column`))
				}
			}
		}
		for _, h := range m3S21HeldOpen {
			id, step := h[0], h[1]
			named := func(l string) bool {
				return strings.HasPrefix(l, "held-open item "+id+" ") || strings.HasPrefix(l, "held-open item "+id+":") || strings.Contains(l, "## Open list has no")
			}
			var rows []map[string]string
			for _, r := range held {
				if r["item"] == id {
					rows = append(rows, r)
				}
			}
			state := ""
			if len(rows) == 1 {
				state = strings.ToLower(rows[0]["state"])
			}
			if len(rows) != 1 || strings.TrimSpace(strings.TrimPrefix(strings.ToLower(rows[0]["closing step"]), "step")) != step ||
				state != "open" && !strings.HasPrefix(state, "open (") {
				add("held-open item "+id+" listed once, open, closing at step "+step, named)
			}
		}
	}

	s20Built := s20ok && len(m3S20GateOracle(s20, s19, s19ok)) == 0
	if !s20Built {
		add("DH-S-20 built", func(l string) bool { return strings.HasPrefix(l, "DH-S-20 is not built") })
	}
	return out
}

// m3S21RecordOracle are the Stage 4.15 record obligations of a DH-S-21 record the
// gate does not read: the authored-not-run rows DH-E-UICONV-2, -4 and -5, the 21.13
// cleanup evidence and the TC-11g corpus.
func m3S21RecordOracle(src string) []string {
	var out []string
	later := m3Table(src, "### Authored here, run later")
	for _, id := range []string{"DH-E-UICONV-2", "DH-E-UICONV-4", "DH-E-UICONV-5"} {
		if !slices.ContainsFunc(later, func(r map[string]string) bool {
			return r["scenario"] == id && strings.HasPrefix(r["result"], "not run")
		}) {
			out = append(out, "the authored-not-run row "+id)
		}
	}
	if !strings.Contains(src, "\nCleanup evidence:") {
		out = append(out, "the 21.13 cleanup evidence")
	}
	if !strings.Contains(src, "TC-11g") {
		out = append(out, "the TC-11g corpus")
	}
	return out
}
