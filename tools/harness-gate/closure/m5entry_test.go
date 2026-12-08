package closure

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func parseM5(t *testing.T, src string) *Record {
	t.Helper()
	rec, err := ParseRecord("DH-S-52.md", strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

var (
	s48Open   = StageState{OpenSteps: []string{"48.1"}}
	s48Closed = StageState{Built: true, Closed: true, ClosedAt: "0123abcd"}
)

// Scenario: Closure refused while M4 is open. DH-S-48 has no closed ClosureRecord and
// DH-S-49 has every step built: a DH-S-49 build start is admitted, and a DH-S-49
// closure record and a DH-S-58 run are refused naming DH-S-48 and D-M5-1.
func TestM5ClosureRefusedWhileM4IsOpen(t *testing.T) {
	states := map[string]StageState{"DH-S-48": s48Open, "DH-S-49": {Built: true}}
	if refused, err := CheckM5StageEntry("DH-S-49", M5BuildStart, states, nil); err != nil || len(refused) != 0 {
		t.Errorf("DH-S-49 build start: refused %q, err %v; want admitted", refused, err)
	}
	for _, tc := range []struct {
		stage string
		run   M5Run
	}{{"DH-S-49", M5StageClosure}, {"DH-S-58", M5AcceptanceRun}} {
		refused, err := CheckM5StageEntry(tc.stage, tc.run, states, nil)
		if err != nil || !slices.ContainsFunc(refused, func(s string) bool { return containsAll(s, "DH-S-48", "D-M5-1", "open: step 48.1") }) {
			t.Errorf("%s %s: refused %q, err %v; want a refusal naming DH-S-48 and D-M5-1", tc.stage, tc.run, refused, err)
		}
	}
	states["DH-S-48"] = s48Closed
	if refused, _ := CheckM5StageEntry("DH-S-49", M5StageClosure, states, nil); len(refused) != 0 {
		t.Errorf("DH-S-49 closure with DH-S-48 closed: refused %q, want admitted", refused)
	}
	if _, err := CheckM5StageEntry("DH-S-48", M5BuildStart, states, nil); err == nil || !strings.Contains(err.Error(), "no harness:DSH-M5 entry line") {
		t.Errorf("DH-S-48 under M5: err %v, want no entry line", err)
	}
}

// D-M5-1 over every M5 stage and every run: while DH-S-48 is open only a gate row, and
// a build start or a rehearsal of a stage other than DH-S-58 and DH-S-59, is admitted;
// once DH-S-48 closes the rule admits every run.
func TestDM51AdmitsOnlyBuildsGateRowsAndRehearsals(t *testing.T) {
	runs := []M5Run{M5BuildStart, M5GateRow, M5StageClosure, M5GuardedRehearsal, M5GuardedCounted, M5AcceptanceRun}
	if len(M5StageEntries) != 11 {
		t.Fatalf("%d M5 entry lines, want DH-S-49..DH-S-59", len(M5StageEntries))
	}
	for stage := range M5StageEntries {
		late := stage == "DH-S-58" || stage == "DH-S-59"
		for _, run := range runs {
			want := run == M5GateRow || (!late && (run == M5BuildStart || run == M5GuardedRehearsal))
			why := CheckDM51(stage, run, s48Open)
			if (why == "") != want {
				t.Errorf("%s %s with DH-S-48 open: refusal %q, want admitted=%v", stage, run, why, want)
			}
			if why != "" && !containsAll(why, stage, "DH-S-48", "D-M5-1") {
				t.Errorf("%s %s: refusal %q does not name the stage, DH-S-48 and D-M5-1", stage, run, why)
			}
			if why := CheckDM51(stage, run, s48Closed); why != "" {
				t.Errorf("%s %s with DH-S-48 closed: refused %q", stage, run, why)
			}
		}
	}
}

// The entry lines of DH-S-58 and DH-S-59: S49..S57 built, the four guarded batches
// complete, and DH-S-58 closed for DH-S-59; a gate row needs none of them.
func TestM5EntryLines(t *testing.T) {
	states := map[string]StageState{"DH-S-48": s48Closed}
	refused, _ := CheckM5StageEntry("DH-S-58", M5AcceptanceRun, states, map[string]BatchState{"52.14": BatchRehearsed, "50.9": BatchComplete})
	for _, want := range []string{"DH-S-49 built", "DH-S-57 built", "52.14 complete; it is rehearsed, not counted", "54.7 complete; it is not recorded", "56.10 complete"} {
		if !slices.ContainsFunc(refused, func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("DH-S-58 run: refusals %q lack %q", refused, want)
		}
	}
	if len(refused) != 9+3 {
		t.Errorf("DH-S-58 run: %d refusals, want 9 unbuilt stages and 3 incomplete batches: %q", len(refused), refused)
	}
	for n := 49; n <= 57; n++ {
		states[stages(n)[0]] = StageState{Built: true}
	}
	all := map[string]BatchState{"50.9": BatchComplete, "52.14": BatchComplete, "54.7": BatchComplete, "56.10": BatchComplete}
	if refused, _ := CheckM5StageEntry("DH-S-58", M5AcceptanceRun, states, all); len(refused) != 0 {
		t.Errorf("DH-S-58 run with its entry met: refused %q", refused)
	}
	if refused, _ := CheckM5StageEntry("DH-S-59", M5BuildStart, states, nil); len(refused) != 1 || !strings.Contains(refused[0], "needs DH-S-58 closed") {
		t.Errorf("DH-S-59 build start: refused %q, want DH-S-58 closed", refused)
	}
	if refused, _ := CheckM5StageEntry("DH-S-54", M5GateRow, nil, nil); len(refused) != 0 {
		t.Errorf("DH-S-54 gate row: refused %q, want admitted", refused)
	}
	for _, b := range M5GuardedBatches {
		if !slices.Contains(M5StageEntries["DH-S-58"].Guarded, b.Step) {
			t.Errorf("guarded batch %s is not on the DH-S-58 entry line", b.Step)
		}
	}
}

const m5Batch5214 = `# DH-S-52

Closure status: closed
Run kind: rehearsal

## Scenarios

| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-BOOT-5 | Windows | guarded | win | 0123abcd | passed | ` + "`52.14-win`" + ` |
| DH-E-EXT-3 | Windows | guarded | win | 0123abcd | passed | ` + "`52.14-win`" + ` |
| DH-E-CONNECT-3 | Linux (WSL) | guarded | wsl | 0123abcd | passed | ` + "`52.14-wsl`" + ` |
| DH-E-UISET-5 | Windows | guarded | win | 0123abcd | passed | ` + "`52.14-win`" + ` |
`

// Scenario: Rehearsal never counts. Guarded records of batch 52.14 marked rehearsal
// with every row passed are "rehearsed, not counted", and DH-S-52 stays unclosable;
// the same rows marked counted complete the batch only once DH-S-48 has closed.
func TestM5RehearsalNeverCounts(t *testing.T) {
	b := M5GuardedBatches["52.14"]
	rec := parseM5(t, m5Batch5214)
	if rec.RunKind != RunKindRehearsal {
		t.Fatalf("run kind %q, want rehearsal", rec.RunKind)
	}
	for _, s48 := range []StageState{s48Open, s48Closed} {
		if st, why := GuardedBatchState(b, rec, s48.Closed); st != BatchRehearsed || len(why) != 1 || !strings.Contains(why[0], "rehearsed, not counted") {
			t.Errorf("rehearsal (DH-S-48 closed %v): %s %q, want rehearsed, not counted", s48.Closed, st, why)
		}
		blockers := M5Ready(&acceptance.Index{}, "DH-S-52", rec, true, s48)
		if !slices.ContainsFunc(blockers, func(s string) bool { return containsAll(s, "52.14", "rehearsed, not counted") }) {
			t.Errorf("M5Ready DH-S-52: blockers %q lack the rehearsed batch", blockers)
		}
		if refusal, _ := M5Close(&acceptance.Index{}, "DH-S-52", rec, true, s48); refusal != ClosedButNotReady {
			t.Errorf("M5Close DH-S-52 rehearsal: refusal %q, want %s", refusal, ClosedButNotReady)
		}
	}

	counted := parseM5(t, strings.Replace(m5Batch5214, "Run kind: rehearsal", "Run kind: `Counted`", 1))
	if st, why := GuardedBatchState(b, counted, true); st != BatchComplete || len(why) != 0 {
		t.Errorf("counted batch, DH-S-48 closed: %s %q, want complete", st, why)
	}
	if st, why := GuardedBatchState(b, counted, false); st != BatchIncomplete || len(why) != 1 || !containsAll(why[0], "DH-S-48", "D-M5-1") {
		t.Errorf("counted batch, DH-S-48 open: %s %q, want incomplete naming DH-S-48 and D-M5-1", st, why)
	}
	failed := parseM5(t, strings.Replace(strings.Replace(m5Batch5214, "Run kind: rehearsal", "Run kind: counted", 1), "| DH-E-EXT-3 | Windows | guarded | win | 0123abcd | passed |", "| DH-E-EXT-3 | Windows | guarded | win | 0123abcd | fail (preflight: chromium) |", 1))
	if st, why := GuardedBatchState(b, failed, true); st != BatchIncomplete || !slices.ContainsFunc(why, func(s string) bool { return strings.Contains(s, "DH-E-EXT-3") }) {
		t.Errorf("counted batch with a failed row: %s %q, want incomplete naming DH-E-EXT-3", st, why)
	}
	// A failed recorded leg counts as ran for a stage (M2-DEC-4) but never completes a
	// batch: every applicable row passed (tech-spec sec. 0.2).
	recorded := strings.Replace(strings.Replace(strings.Replace(m5Batch5214, "Run kind: rehearsal", "Run kind: counted", 1),
		"| Scenario | Variant | Venue |", "| Scenario | Variant | Leg | Venue |", 1), "| --- | --- | --- |", "| --- | --- | --- | --- |", 1)
	recorded = strings.Replace(strings.ReplaceAll(recorded, " | guarded |", " | required | guarded |"),
		"| DH-E-EXT-3 | Windows | required | guarded | win | 0123abcd | passed |", "| DH-E-EXT-3 | Windows | recorded | guarded | win | 0123abcd | failed |", 1)
	if st, why := GuardedBatchState(b, parseM5(t, recorded), true); st != BatchIncomplete || len(why) != 2 ||
		!containsAll(why[0], "DH-E-EXT-3", "recorded leg", "a fail makes the batch incomplete") {
		t.Errorf("counted batch with a failed recorded leg: %s %q, want incomplete naming DH-E-EXT-3", st, why)
	}
	unmarked := parseM5(t, strings.Replace(m5Batch5214, "Run kind: rehearsal\n", "", 1))
	if st, why := GuardedBatchState(b, unmarked, true); st != BatchIncomplete || len(why) != 1 || !strings.Contains(why[0], "Run kind: counted") {
		t.Errorf("unmarked batch: %s %q, want incomplete asking for a run kind", st, why)
	}
}

// The M5 held-open register: H-15 and H-20 close at 50.8, H-16..H-18 at 52.13, H-19 is
// withdrawn and never open, and the register reads empty once both steps close
// (M5-DOD-6). Each item M4 opened for an M5 step is on it with the same closing step.
func TestM5HeldOpenRegister(t *testing.T) {
	closedSteps := func(steps ...string) func(string) bool {
		return func(s string) bool { return slices.Contains(steps, s) }
	}
	if got := M5StillHeldOpen(closedSteps()); len(got) != 5 || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "H-19") }) {
		t.Errorf("nothing closed: %q, want H-15..H-18 and H-20, never H-19", got)
	}
	if got := M5StillHeldOpen(closedSteps("50.8")); !slices.Equal(got, []string{"H-16 (closes at step 52.13)", "H-17 (closes at step 52.13)", "H-18 (closes at step 52.13)"}) {
		t.Errorf("50.8 closed: %q", got)
	}
	if got := M5RegisterBlockers(closedSteps("52.13")); len(got) != 2 || !containsAll(got[0], "H-15", "M5-DOD-6") {
		t.Errorf("52.13 closed: blockers %q, want H-15 and H-20 naming M5-DOD-6", got)
	}
	if got := M5RegisterBlockers(closedSteps("50.8", "52.13")); len(got) != 0 {
		t.Errorf("50.8 and 52.13 closed: blockers %q, want the register empty", got)
	}
	for _, h := range M4HeldOpen {
		if h.OpeningStep == "" {
			continue
		}
		if !slices.ContainsFunc(M5HeldOpen, func(m M5HeldItem) bool { return m.ID == h.ID && m.ClosingStep == h.ClosingStep }) {
			t.Errorf("M4 item %s (closes at %s) is not on the M5 register", h.ID, h.ClosingStep)
		}
	}
}

// m5Record is an in-memory M5 stage record: its status, run kind, a commit for each of
// steps, empty manual tables, and the scenario rows given as "Scenario | Variant |
// Venue | Environment | Commit | Result | Artifacts" cells.
func m5Record(t *testing.T, stage, status, runKind string, steps []string, rows ...string) *Record {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nClosure status: %s\n", stage, status)
	if runKind != "" {
		fmt.Fprintf(&b, "Run kind: %s\n", runKind)
	}
	fmt.Fprintf(&b, "\n%s\n\n| Step | Deliverable | Commit |\n| --- | --- | --- |\n", StepsHeading)
	for _, s := range steps {
		fmt.Fprintf(&b, "| %s | -- | 0123abcd |\n", s)
	}
	fmt.Fprintf(&b, "\n%s\n\n| Scenario | Variant | Venue | Environment | Commit | Result | Artifacts |\n| --- | --- | --- | --- | --- | --- | --- |\n", ScenariosHeading)
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s |\n", r)
	}
	fmt.Fprintf(&b, "\n%s\n\n| Step | Check | Seen | Operator | Commit | Label |\n| --- | --- | --- | --- | --- | --- |\n", ManualChecksHeading)
	fmt.Fprintf(&b, "\n%s\n\n| Default | Raised in | Confirmed | By | Commit |\n| --- | --- | --- | --- | --- |\n", OwnerDefaultsHeading)
	rec, err := ParseRecord(stage+".md", strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// Scenario: The held-open register is empty at M5 close. With DH-S-58 and DH-S-59
// closed the milestone holds only once step 50.8 and step 52.13 are recorded built
// and their batches counted: a step without its commit keeps H-16..H-18 open, a
// rehearsed batch keeps H-15 and H-20 open, and the milestone refuses M5 while any
// item is open (M5-DOD-6).
func TestM5MilestoneNeedsTheRegisterEmpty(t *testing.T) {
	x := &acceptance.Index{Stages: []acceptance.Stage{{ID: "DH-S-58", Scenarios: []acceptance.Entry{{ID: "DH-E-HOST-3"}}}}}
	batch := func(step string) []string {
		var rows []string
		for _, id := range M5GuardedBatches[step].Scenarios {
			if id == "DH-E-STORE-4" {
				rows = append(rows, id+" | Windows | guarded | -- | -- | open (credential policy) | --")
			} else {
				rows = append(rows, id+" | Windows | guarded | win | 0123abcd | passed | `run`")
			}
		}
		return rows
	}
	without := func(stage, step string) []string {
		return slices.DeleteFunc(M5Steps(stage), func(s string) bool { return s == step })
	}
	records := map[string]*Record{
		"DH-S-50": m5Record(t, "DH-S-50", "open", "counted", M5Steps("DH-S-50"), batch("50.9")...),
		"DH-S-52": m5Record(t, "DH-S-52", "open", "counted", M5Steps("DH-S-52"), batch("52.14")...),
		"DH-S-58": m5Record(t, "DH-S-58", "closed", "", nil, "DH-E-HOST-3 | Windows | acceptance | win | 0123abcd | passed | `run`"),
		"DH-S-59": m5Record(t, "DH-S-59", "closed", "", M5Steps("DH-S-59")),
	}
	if got := M5MilestoneBlockers(x, records, s48Closed); len(got) != 0 {
		t.Fatalf("every condition holds: blockers %q, want the milestone reached", got)
	}

	records["DH-S-52"] = m5Record(t, "DH-S-52", "open", "counted", without("DH-S-52", "52.13"), batch("52.14")...)
	got := M5MilestoneBlockers(x, records, s48Closed)
	if len(got) != 3 || !containsAll(got[0], "H-16", "52.13", "M5-DOD-6") || !containsAll(got[2], "H-18") {
		t.Errorf("step 52.13 without its commit: blockers %q, want H-16, H-17 and H-18", got)
	}
	records["DH-S-50"] = m5Record(t, "DH-S-50", "open", "rehearsal", M5Steps("DH-S-50"), batch("50.9")...)
	if got := M5MilestoneBlockers(x, records, s48Closed); len(got) != 5 || !containsAll(got[0], "H-15", "50.8") {
		t.Errorf("batch 50.9 rehearsed: blockers %q, want H-15 and H-20 too", got)
	}
	if got := M5MilestoneBlockers(x, records, s48Open); !slices.ContainsFunc(got, func(s string) bool { return containsAll(s, "DH-S-58 is not closed", "DH-S-48", "D-M5-1") }) {
		t.Errorf("DH-S-48 open: blockers %q, want DH-S-58 refused by D-M5-1", got)
	}
}
