package closure

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The eleven committed harness:DSH-M5 skeletons (implementation-plan Stage 1.2) parse
// open with their shape, a row for every step owed, every
// scenario pending, the guarded batches, the DH-S-58 list of the index and the later
// rows each build stage authors, and pass
// "records --story harness:DSH-M5" while DH-S-48 is open. Each step of
// DH-S-49 to DH-S-57 names the full hash of the commit that built it (Stage 11.1, step 1),
// but a guarded batch's step names none until the batch is counted. What keeps each
// record from reading built is listed exactly (m5BuiltProblems). A stage
// with a guarded batch may hold its rehearsal, which never counts (D-M5-1, P-213):
// then each of its guarded rows has an outcome of the M5 vocabulary, and every other row
// is still pending; a scenario of a batch's Lanes has a row on each of those lanes, then
// its macOS row.
func TestCommittedM5SkeletonRecords(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if p := CheckM5Records(root, x, StageState{}, nil); len(p) != 0 {
		t.Errorf("CheckM5Records = %q, want none", p)
	}
	guarded, lanes := map[string][]string{}, map[string][]string{}
	for _, b := range M5GuardedBatches {
		stage := "DH-S-" + strings.SplitN(b.Step, ".", 2)[0]
		guarded[stage] = append(guarded[stage], b.Scenarios...)
		for id, on := range b.Lanes {
			lanes[id] = append(slices.Clone(on), "macos")
		}
	}
	accStage, ok := x.Stage(acceptance.M5AcceptanceStage)
	if !ok {
		t.Fatalf("index has no %s", acceptance.M5AcceptanceStage)
	}
	authoredBy := map[string][]string{}
	for _, e := range accStage.Scenarios {
		authoredBy[e.Authored] = append(authoredBy[e.Authored], e.ID)
	}
	for _, stage := range M5Stages {
		rec, err := ReadRecord(root, M5Story, stage)
		if err != nil {
			t.Fatal(err)
		}
		rehearsed := rec.RunKind == RunKindRehearsal && len(guarded[stage]) > 0
		if rec.Status != StatusOpen || rec.RunKind != "" && !rehearsed {
			t.Errorf("%s: status %s, run kind %q; want open with no run kind, or a guarded batch's rehearsal", stage, rec.Status, rec.RunKind)
		}
		if p := M5ShapeProblems(rec); len(p) != 0 {
			t.Errorf("%s: shape %q", stage, p)
		}
		if m := m5Story.Obligations[stage].Missing(rec, true); len(m) != 0 {
			t.Errorf("%s: steps owed %q", stage, m)
		}
		if n := len(rec.Steps.Rows); n != len(M5Steps(stage)) {
			t.Errorf("%s: %d step rows, want %d", stage, n, len(M5Steps(stage)))
		}
		for _, r := range rec.Steps.Rows {
			step, c := r.Get("step"), r.Get("commit")
			if _, batch := M5GuardedBatches[step]; batch || stage == acceptance.M5AcceptanceStage || stage == "DH-S-59" {
				if c != "" {
					t.Errorf("%s:%d: step %s has commit %q, want none", rec.Path, r.Line, step, c)
				}
			} else if !fullHash.MatchString(c) {
				t.Errorf("%s:%d: step %s has commit %q, want the full hash of the commit that built it", rec.Path, r.Line, step, c)
			}
		}
		var g, acc, later []string
		ran := map[string][]string{}
		for _, r := range rec.Scenarios.Rows {
			if rehearsed && r.Get("venue") == "guarded" {
				if why := rehearsedProblem(stage, r); why != "" {
					t.Errorf("%s:%d: rehearsed row %s", rec.Path, r.Line, why)
				}
			} else if res := r.Get("result"); res != ResultPending {
				t.Errorf("%s:%d: %s reads %q; want %s", rec.Path, r.Line, r.Get("scenario"), res, ResultPending)
			}
			switch r.Get("venue") {
			case "guarded":
				id := r.Get("scenario")
				if rehearsed && len(lanes[id]) > 0 {
					ran[id] = append(ran[id], r.Get("lane"))
					if len(ran[id]) > 1 {
						continue
					}
				}
				g = append(g, id)
			case "acceptance":
				acc = append(acc, r.Get("scenario"))
			case "later":
				later = append(later, r.Get("scenario"))
			}
		}
		if !slices.Equal(g, guarded[stage]) {
			t.Errorf("%s: guarded rows %v, want %v", stage, g, guarded[stage])
		}
		for id, on := range ran {
			if !slices.Equal(on, lanes[id]) {
				t.Errorf("%s: %s has rows on lanes %q, want %q", stage, id, on, lanes[id])
			}
		}
		if stage == acceptance.M5AcceptanceStage && !sameSet(acc, entryIDs(accStage)) {
			t.Errorf("%s: acceptance rows %v, want the index's %v", stage, acc, entryIDs(accStage))
		}
		// A later row is a scenario this stage authors (M5-W-5), which the index records
		// as the authored: field of its DH-S-58 entry.
		if !sameSet(later, authoredBy[stage]) {
			t.Errorf("%s: later rows %v, want the %s entries authored here %v", stage, later, acceptance.M5AcceptanceStage, authoredBy[stage])
		}
	}
	problems, err := m5BuiltProblems(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// m5Unseen are the manual-check rows, by step and the start of their check, whose label
// says that no person has looked; each label keeps its stage from reading built (P-285 (4)).
var m5Unseen = []struct{ stage, step, check, label string }{
	{"DH-S-52", "52.10", "Stop a background workflow", "seen-by-agent"},
	{"DH-S-53", "53.4", "Kill the host", "seen-by-agent"},
	{"DH-S-53", "53.4", "Drive a signed-in site", "seen-by-agent"},
	{"DH-S-56", "56.1", "Every credential is masked", "golden review"},
}

// m5BuiltProblems compares M5BuiltBlockers of each M5 record under root with the exact
// list its stage is known to have: the blank commit of a guarded batch's step, and of
// every step of DH-S-58 and DH-S-59, and the label of each row of m5Unseen. It names the
// record and each blocker that is extra or missing.
func m5BuiltProblems(root string) ([]string, error) {
	var out []string
	for _, stage := range M5Stages {
		rec, err := ReadRecord(root, M5Story, stage)
		if err != nil {
			return nil, err
		}
		var want []string
		for _, r := range rec.Steps.Rows {
			step := r.Get("step")
			if _, batch := M5GuardedBatches[step]; batch || stage == acceptance.M5AcceptanceStage || stage == "DH-S-59" {
				want = append(want, fmt.Sprintf("step %s (%s): no commit SHA recorded", step, r.Get("deliverable")))
			}
		}
		for _, u := range m5Unseen {
			if u.stage != stage {
				continue
			}
			check := u.check
			for _, r := range rec.ManualChecks.Rows {
				if r.Get("step") == u.step && strings.HasPrefix(r.Get("check"), u.check) {
					check = r.Get("check")
				}
			}
			want = append(want, fmt.Sprintf("manual check of step %s (%q): label %q, want manual (impl.md sec. 7.3)", u.step, check, u.label))
		}
		got := M5BuiltBlockers(stage, rec)
		for _, b := range got {
			if i := slices.Index(want, b); i >= 0 {
				want = slices.Delete(want, i, i+1)
			} else {
				out = append(out, fmt.Sprintf("%s: extra built blocker: %s", stage, b))
			}
		}
		for _, b := range want {
			out = append(out, fmt.Sprintf("%s: missing built blocker: %s", stage, b))
		}
	}
	return out, nil
}

// One changed cell of a record is one blocker too many or too few, named with its record.
func TestM5BuiltBlockersAreExact(t *testing.T) {
	const evidence = "docs/stories/harness-DSH-M5/evidence"
	for _, c := range []struct {
		name, stage, row string // the row's start, which one line of the record has
		column           int
		value, want      string
	}{
		{"as committed", "DH-S-49", "", 0, "", ""},
		{"manual commit", "DH-S-54", "| 54.2 | Delete a session", 5, "iteration 1 on 68cfd21a", `DH-S-54: extra built blocker: manual check of step 54.2 ("Delete a session`},
		{"label", "DH-S-49", "| 49.7 | Delete an attachment", 6, "seen-by-agent", `DH-S-49: extra built blocker: manual check of step 49.7 ("Delete an attachment`},
		{"step commit", "DH-S-52", "| 52.14 | DH-D-BOOT-10", 3, strings.Repeat("a", 40), "DH-S-52: missing built blocker: step 52.14 (DH-D-BOOT-10): no commit SHA recorded"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			to := filepath.Join(root, filepath.FromSlash(evidence))
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, stage := range M5Stages {
				text, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(evidence), stage+".md"))
				if err != nil {
					t.Fatal(err)
				}
				if stage == c.stage && c.row != "" {
					lines := strings.Split(string(text), "\n")
					i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, c.row) })
					if i < 0 {
						t.Fatalf("%s has no row %q", stage, c.row)
					}
					cells := strings.Split(lines[i], "|")
					cells[c.column] = " " + c.value + " "
					lines[i] = strings.Join(cells, "|")
					text = []byte(strings.Join(lines, "\n"))
				}
				if err := os.WriteFile(filepath.Join(to, stage+".md"), text, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := m5BuiltProblems(root)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want)) {
				t.Errorf("m5BuiltProblems = %q, want one that starts with %q, or none when it is empty", got, c.want)
			}
		})
	}
}

// fullHash matches a full commit hash.
var fullHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// failOutcome matches "fail" and "fail (<diagnostic>)".
var failOutcome = regexp.MustCompile(`^fail(?: \(.*\S.*\))?$`)

// rehearsedProblem is why row r of stage's rehearsed batch holds no outcome of the M5
// vocabulary (evidence/README.md, "Outcome vocabulary"), or "". It holds the row to
// rowInvariants, as closing the stage does, and then takes only an outcome a run can
// have: open, blocked, manual and the like say that no run was made.
func rehearsedProblem(stage string, r Row) string {
	name, result := r.Get("scenario"), r.Get("result")
	if why := rowInvariants(r, name, stageRules(stage)); why != "" {
		return why
	}
	if m := preflightResult.FindStringSubmatch(result); m != nil && (m[1] == "" || !preflightLinked(r)) {
		return fmt.Sprintf("%s: result %q needs its service and its preflight record linked", name, result)
	}
	if result == "passed" || result == ResultMacOSReturnStage || failOutcome.MatchString(result) || m5Excluded(result) {
		return ""
	}
	return fmt.Sprintf("%s: %q is no outcome of the M5 vocabulary", name, result)
}

func TestRehearsedRowHoldsAnM5Outcome(t *testing.T) {
	const linked = "[preflight record](runs/r.txt#preflight)"
	dropped := DroppedEnvironment("hosted-oauth-mcp")
	for _, c := range []struct {
		scenario, variant, result, artifacts string
		ok                                   bool
	}{
		{"DH-E-BOOT-5", "Linux (WSL)", "passed", "", true},
		{"DH-E-BOOT-5", "Linux (WSL)", "fail", "", true},
		{"DH-E-BOOT-5", "Linux (WSL)", "fail (the copy stayed)", "", true},
		{"DH-E-BOOT-5", "Linux (WSL)", PreflightFailure("claude-code"), linked, true},
		{"DH-E-CONNECT-3", "Linux (WSL)", dropped, linked, true},
		{"DH-E-STORE-4", "Linux (WSL)", ResultCredentialPolicy, "", true},
		{"DH-E-BOOT-5", "macOS", ResultMacOSReturnStage, "", true},

		{"DH-E-BOOT-5", "Linux (WSL)", "", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", ResultPending, "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "skip", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "skipped (no route)", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "looks good", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "passed but flaky", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "fail ()", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "blocked", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "manual", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", "not run (no time)", "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", PreflightFailure("claude-code"), "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", PreflightFailure(""), linked, false},
		{"DH-E-CONNECT-3", "Linux (WSL)", dropped, "[preflight record](runs/r.txt)", false},
		{"DH-E-CONNECT-3", "Linux (WSL)", DroppedEnvironment(""), linked, false},
		{"DH-E-BOOT-5", "Linux (WSL)", ResultCredentialPolicy, "", false},
		{"DH-E-BOOT-5", "Linux (WSL)", ResultMacOSReturnStage, "", false},
		{"DH-E-BOOT-5", "macOS", "passed", "", false},
	} {
		r := Row{Cells: map[string]string{"scenario": c.scenario, "variant": c.variant, "result": c.result, "artifacts": c.artifacts}}
		if why := rehearsedProblem("DH-S-52", r); (why == "") != c.ok {
			t.Errorf("%s on %s, result %q, artifacts %q: problem %q, want accepted %v", c.scenario, c.variant, c.result, c.artifacts, why, c.ok)
		}
	}
}

// closure.M5GuardedBatches and acceptance.M5GuardedIndex (which acceptance cannot take
// from closure) list the same guarded scenarios per build stage.
func TestM5GuardedBatchesMatchIndexLists(t *testing.T) {
	for _, b := range M5GuardedBatches {
		stage := "DH-S-" + strings.SplitN(b.Step, ".", 2)[0]
		if !slices.Equal(b.Scenarios, acceptance.M5GuardedIndex[stage]) {
			t.Errorf("batch %s = %v, acceptance.M5GuardedIndex[%s] = %v", b.Step, b.Scenarios, stage, acceptance.M5GuardedIndex[stage])
		}
	}
	if len(M5GuardedBatches) != len(acceptance.M5GuardedIndex) {
		t.Errorf("%d guarded batches, %d guarded index keys", len(M5GuardedBatches), len(acceptance.M5GuardedIndex))
	}
}

func entryIDs(s acceptance.Stage) []string {
	var out []string
	for _, e := range s.Scenarios {
		out = append(out, e.ID)
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
