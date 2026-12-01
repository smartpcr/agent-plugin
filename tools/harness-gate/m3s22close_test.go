package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m3S22CloseCmds are the Stage 5.12 commands, in the order the closing PR runs them:
// ready (acceptance, no --built), close, records and milestone.
var m3S22CloseCmds = [][]string{
	{"ready", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
	{"close", "--story", "harness:DSH-M3", "--stage", "DH-S-22"},
	{"records", "--story", "harness:DSH-M3"},
	{"milestone", "--story", "harness:DSH-M3"},
}

// m3S22OpenLegs are the ready blockers of a DH-S-22 record whose 22.1..22.11 rows
// passed and whose 22.12 legs have the Stage 5.11 form: exactly the fourteen legs.
func m3S22OpenLegs() []string {
	var want []string
	for _, id := range m3S22Step12IDs {
		want = append(want, fmt.Sprintf("%s [firefox]: result %q: a manual run is recorded, never passed; it leaves its step open (M3-C-7)", id, m3S22Step12Walk(id)))
	}
	for _, id := range m3S22Step12IDs {
		want = append(want, fmt.Sprintf("%s [safari]: result %q: not run counts as open (M2-C-2)", id, m3S22Step12Safari))
	}
	return want
}

// Scenario "Closure line follows the record" (Stage 5.12) over the s22_open fixture:
// a DH-S-22 record whose steps 22.1..22.11 passed and whose 22.12 legs are open, after
// DH-S-19 and DH-S-21 records whose guarded rows passed, with closure.md declaring
// "M3 reached: no". ready exits 1 naming exactly the 22.12 legs (DH-E-UICONV-1 among
// them), so the status line stays open and close refuses not-yet-closed; records exits
// 0 (the declaration is valid shape); milestone exits 1 with one blocker naming step
// 22.12 and DH-E-UICONV-1 and no other step. The committed golden is the transcript.
func TestM3S22ClosureLineFollowsRecord(t *testing.T) {
	root := m3EnteredTree(t, "s22_open")
	ev := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence")
	for file, line := range map[string]string{"DH-S-22.md": "\nClosure status: open\n", "closure.md": "\nM3 reached: no.\n"} {
		b, err := os.ReadFile(filepath.Join(ev, file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.ReplaceAll(string(b), "\r\n", "\n"), line) {
			t.Fatalf("s22_open %s does not read %q", file, strings.TrimSpace(line))
		}
	}

	var transcript strings.Builder
	codes := map[string]int{}
	outs := map[string]string{}
	for _, cmd := range m3S22CloseCmds {
		code, stdout, stderr := runClosureGate(t, append(append([]string{}, cmd...), "--root", root)...)
		if stderr != "" {
			t.Errorf("%s: stderr:\n%s", cmd[0], stderr)
		}
		codes[cmd[0]], outs[cmd[0]] = code, stdout
		fmt.Fprintf(&transcript, "$ harness-gate %s\nexit %d\n%s\n", strings.Join(cmd, " "), code, stdout)
	}

	if got := conditionLines(outs["ready"]); codes["ready"] != 1 || !slices.Equal(got, m3S22OpenLegs()) {
		t.Errorf("ready DH-S-22: exit %d, want 1 naming exactly the 22.12 legs\ngot:\n%s", codes["ready"], strings.Join(got, "\n"))
	}
	if !strings.Contains(outs["ready"], "DH-E-UICONV-1 [firefox]") || !strings.Contains(outs["ready"], "DH-E-UICONV-1 [safari]") {
		t.Errorf("ready DH-S-22 does not name DH-E-UICONV-1 (M3-DEC-4)\n%s", outs["ready"])
	}
	if codes["close"] != 1 || !strings.Contains(outs["close"], "REFUSED "+closure.NotYetClosed) {
		t.Errorf("close DH-S-22: exit %d, want 1 refusing %s\n%s", codes["close"], closure.NotYetClosed, outs["close"])
	}
	if codes["records"] != 0 {
		t.Errorf("records: exit %d, want 0 (M3 reached: no is valid shape)\n%s", codes["records"], outs["records"])
	}
	m := conditionLines(outs["milestone"])
	if codes["milestone"] != 1 || !strings.HasPrefix(outs["milestone"], "harness-gate milestone: harness:DSH-M3 M3: REFUSED, 1 blocker:\n") || len(m) != 1 ||
		!m3Contains(m[0], []string{"M3 refused: DH-S-22 is not closed (" + closure.NotYetClosed + ")", "open steps: 22.12 (", "DH-E-UICONV-1 [firefox]", "DH-E-UICONV-1 [safari]"}) {
		t.Fatalf("milestone: exit %d, want 1 with one blocker naming 22.12 and DH-E-UICONV-1\n%s", codes["milestone"], outs["milestone"])
	}
	_, open, _ := strings.Cut(m[0], "open steps: ")
	if strings.Count(open, "(") != 1 {
		t.Errorf("milestone names open steps other than 22.12: %s", open)
	}

	compareM3Golden(t, filepath.Join("testdata", "closure", "m3", "s22_open.golden"), transcript.String())
}

// Step 22.12 is the only step the milestone names while the other rows pass: with a
// 22.8 row failed as well it names 22.8 and 22.12, and with every 22.12 leg passed it
// names no open step (DH-S-22 still reads open, so the stage is still refused).
func TestM3S22MilestoneNamesOpenSteps(t *testing.T) {
	const chat = "| DH-E-UICHAT-5 | chromium | acceptance | required | replay | windows/amd64; Chromium 138.0.7204.49 | 0a1b2c3 | passed |"
	root := m3EnteredTree(t, "s22_open")
	m3Edit(t, root, "DH-S-22", chat, strings.Replace(chat, "| passed |", "| failed (timeout) |", 1))
	_, stdout, _ := runClosureGate(t, "milestone", "--story", "harness:DSH-M3", "--root", root)
	if !m3Contains(stdout, []string{"open steps: 22.8 (DH-E-UICHAT-5 [chromium]); 22.12 ("}) {
		t.Errorf("milestone does not name 22.8 before 22.12\n%s", stdout)
	}

	root = m3EnteredTree(t, "s22_open")
	rec := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md")
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	src = strings.ReplaceAll(src, "| manual (Firefox 140.0.2; 9 items: 8 pass, 1 differ) |", "| passed |")
	src = strings.ReplaceAll(src, "| "+m3S22Step12Safari+" |", "| passed |")
	if err := os.WriteFile(rec, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := m3S22Cmd(t, root); code != 0 {
		t.Fatalf("ready DH-S-22 with every 22.12 leg passed: exit %d, want 0\n%s", code, stdout)
	}
	code, stdout, _ := runClosureGate(t, "milestone", "--story", "harness:DSH-M3", "--root", root)
	if code != 1 || !strings.Contains(stdout, "DH-S-22 is not closed ("+closure.NotYetClosed+")") || strings.Contains(stdout, "open steps") {
		t.Errorf("milestone with every row passed and the status line open: exit %d, want 1 refusing not-yet-closed with no open step\n%s", code, stdout)
	}
}

// Open steps follow Ready's evidence rules, not the result cell alone: a passed replay
// row of a real-model scenario (M3-C-6), a passed row whose evidence reads manual
// (M3-C-7) and a passed row with no artifacts (M2-DEC-5) each leave the step open, so
// the refusal still names 22.9 (M3-DOD-7: every open step is named).
func TestM3S22OpenStepsFollowEvidenceRules(t *testing.T) {
	const human = "| DH-E-HUMAN-1 | chromium | acceptance | required | real-model | windows/amd64; Chromium 138.0.7204.49; claude-sonnet-4-5 | 0a1b2c3 | passed | evidence/runs/DH-S-22-DH-E-HUMAN-1-chromium-0a1b2c3.txt |"
	for _, tc := range []struct{ name, row string }{
		{"replay evidence", strings.Replace(human, "| real-model |", "| replay |", 1)},
		{"manual evidence", strings.Replace(human, "| real-model |", "| manual |", 1)},
		{"no artifacts", strings.Replace(human, "evidence/runs/DH-S-22-DH-E-HUMAN-1-chromium-0a1b2c3.txt |", " |", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := m3EnteredTree(t, "s22_open")
			m3Edit(t, root, "DH-S-22", human, tc.row)
			if code, stdout, _ := m3S22Cmd(t, root); code == 0 || !strings.Contains(stdout, "DH-E-HUMAN-1") {
				t.Fatalf("ready DH-S-22: exit %d, want non-zero naming DH-E-HUMAN-1\n%s", code, stdout)
			}
			code, stdout, _ := runClosureGate(t, "milestone", "--story", "harness:DSH-M3", "--root", root)
			if code != 1 || !strings.Contains(stdout, "open steps: 22.9 (DH-E-HUMAN-1 [chromium]); 22.12 (") {
				t.Errorf("milestone: exit %d, want 1 naming open step 22.9 before 22.12\n%s", code, stdout)
			}
		})
	}
	// A real-model row of the same variant, venue and leg closes the step beside the
	// replayed one, as Ready counts it.
	root := m3EnteredTree(t, "s22_open")
	m3Edit(t, root, "DH-S-22", human, strings.Replace(human, "| real-model |", "| replay |", 1)+"\n"+human)
	_, stdout, _ := runClosureGate(t, "milestone", "--story", "harness:DSH-M3", "--root", root)
	if strings.Contains(stdout, "22.9 (") {
		t.Errorf("replay row beside a passed real-model row: milestone still names 22.9\n%s", stdout)
	}
}

func compareM3Golden(t *testing.T, golden, got string) {
	t.Helper()
	if *updateGolden {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI: regenerate the golden locally and review the diff")
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update locally to create it): %v", err)
	}
	if norm := strings.ReplaceAll(string(want), "\r\n", "\n"); norm != got {
		t.Errorf("output differs from %s\n--- got\n%s--- want\n%s", golden, got, norm)
	}
}

var builtThroughLine = regexp.MustCompile(`(?m)^built-through:\s*(\S+)\s*$`)

// m3S22M3Stages are the M3 stages built-through may reach only once their records
// close (impl.md sec. 3.3: a stage raises built-through when it closes).
var m3S22M3Stages = []string{"DH-S-19", "DH-S-20", "DH-S-21", "DH-S-22"}

// m3IndexAheadProblems is the oracle of scenario "Index not ahead of evidence" (Stage
// 5.12), read from the files under root and the gate's close: every M3 stage at or
// below the index's built-through must have a record that close accepts (--built for
// DH-S-19..21); a stage past the last closed one is never marked built.
func m3IndexAheadProblems(t *testing.T, root string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "test", "harness", "acceptance-index.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	mm := builtThroughLine.FindStringSubmatch(strings.ReplaceAll(string(b), "\r\n", "\n"))
	if mm == nil {
		return []string{"no built-through line"}
	}
	through, ok := acceptance.StageNumber(mm[1])
	if !ok {
		return []string{fmt.Sprintf("built-through %q is not a stage ID", mm[1])}
	}
	var out []string
	for _, stage := range m3S22M3Stages {
		if n, _ := acceptance.StageNumber(stage); n > through {
			continue
		}
		args := []string{"close", "--story", "harness:DSH-M3", "--stage", stage, "--root", root}
		if stage != "DH-S-22" {
			args = append(args, "--built")
		}
		if code, stdout, _ := runClosureGate(t, args...); code != 0 {
			first, _, _ := strings.Cut(stdout, "\n")
			out = append(out, fmt.Sprintf("built-through %s marks %s built, but close exits %d: %s", mm[1], stage, code, first))
		}
	}
	return out
}

// Scenario "Index not ahead of evidence" (Stage 5.12) over the fixture and damaged
// copies of its index: the s22_open index (built-through DH-S-18, below every M3
// stage) holds; built-through raised to DH-S-19 or DH-S-22 while those records read
// open is named, stage by stage.
func TestM3S22IndexNotAheadOfEvidence(t *testing.T) {
	root := m3EnteredTree(t, "s22_open")
	if p := m3IndexAheadProblems(t, root); len(p) != 0 {
		t.Errorf("s22_open: %q", p)
	}
	for _, tc := range []struct {
		through string
		want    []string
	}{
		{"DH-S-19", []string{"DH-S-19"}},
		{"DH-S-22", m3S22M3Stages},
	} {
		t.Run(tc.through, func(t *testing.T) {
			root := m3EnteredTree(t, "s22_open")
			idx := filepath.Join(root, "test", "harness", "acceptance-index.yaml")
			b, err := os.ReadFile(idx)
			if err != nil {
				t.Fatal(err)
			}
			src := builtThroughLine.ReplaceAllString(strings.ReplaceAll(string(b), "\r\n", "\n"), "built-through: "+tc.through)
			if err := os.WriteFile(idx, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			got := m3IndexAheadProblems(t, root)
			if len(got) != len(tc.want) {
				t.Fatalf("built-through %s: %d problems %q, want one per %v", tc.through, len(got), got, tc.want)
			}
			for i, stage := range tc.want {
				if !strings.Contains(got[i], "marks "+stage+" built") {
					t.Errorf("problem %d %q does not name %s", i, got[i], stage)
				}
			}
		})
	}
}

// Scenarios "Closure line follows the record" and "Index not ahead of evidence"
// (Stage 5.12) over the live repository, state-relative: while no M3 record exists the
// M3 entry must still refuse (M3-DEC-1: the record may not precede it) and built-through
// must reach no M3 stage; once the records exist, ready DH-S-22 exits 1 while 22.12 is
// open, close refuses, records exits 0, milestone refuses naming 22.12 and
// DH-E-UICONV-1, closure.md reads "M3 reached: no", and the index is not ahead.
func TestM3S22ClosureLiveRecord(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "test", "harness", "acceptance-index.yaml")); err != nil {
		t.Skipf("not run inside the repository: %v", err)
	}
	for _, p := range m3IndexAheadProblems(t, root) {
		t.Errorf("the live index is ahead of the evidence: %s", p)
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md")); os.IsNotExist(err) {
		code, stdout, stderr := m3S22Entry(t, root)
		if code == 0 {
			t.Fatalf("the M3 entry holds but evidence/DH-S-22.md is missing; Stage 5.12 owes it\n%s%s", stdout, stderr)
		}
		if p := m3S22EntryRefusalProblem(code, stdout, stderr); p != "" {
			t.Fatal(p)
		}
		// The live record is a Stage 5.12 deliverable; without it the closure
		// assertions below have not run, so report SKIP (stage open), never PASS.
		t.Skipf("Stage 5.12 OPEN: docs/stories/harness-DSH-M3/evidence/DH-S-22.md and closure.md are not committed; " +
			"the M3 entry refuses as M3-DEC-1 requires, but the live closure assertions (ready/close/milestone/closure.md) did not run")
	}
	codes := map[string]int{}
	outs := map[string]string{}
	for _, cmd := range m3S22CloseCmds {
		code, stdout, stderr := runClosureGate(t, append(append([]string{}, cmd...), "--root", root)...)
		t.Logf("live %s (exit %d):\n%s%s", cmd[0], code, stdout, stderr)
		codes[cmd[0]], outs[cmd[0]] = code, stdout
	}
	if codes["ready"] != 1 || !strings.Contains(outs["ready"], "DH-E-UICONV-1 [") {
		t.Errorf("ready DH-S-22: exit %d, want 1 naming DH-E-UICONV-1 while 22.12 is open", codes["ready"])
	}
	if codes["close"] != 1 {
		t.Errorf("close DH-S-22: exit %d, want 1 while 22.12 is open", codes["close"])
	}
	if codes["records"] != 0 {
		t.Errorf("records: exit %d, want 0", codes["records"])
	}
	if codes["milestone"] != 1 || !m3Contains(outs["milestone"], []string{"M3: REFUSED", "22.12 (", "DH-E-UICONV-1 ["}) {
		t.Errorf("milestone: exit %d, want 1 naming 22.12 and DH-E-UICONV-1", codes["milestone"])
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "closure.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^M3 reached: no\.?\s*$`).Match(b) {
		t.Errorf("closure.md does not declare \"M3 reached: no\" while 22.12 is open (M3-DOD-7)")
	}
}
