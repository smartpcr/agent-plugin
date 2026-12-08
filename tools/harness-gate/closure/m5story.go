package closure

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// ResultPending is the result of a scenario row of an M5 skeleton record that has not
// run (implementation-plan Stage 1.2): not a run, so D-M5-1 does not refuse it, and
// not an outcome, so it never closes its stage (judge reads it as unknown).
const ResultPending = "pending"

// M5Stages are the stages of harness:DSH-M5 (impl.md DH-S-49..DH-S-59): DH-S-58 is its
// acceptance stage, every other closes with --built.
var M5Stages = stages(49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 59)

// m5StepCount is the number of impl.md steps each M5 stage record owes a row; DH-S-51
// owes 51.1..51.3, since DH-ADR-41 withdrew 51.4..51.6.
var m5StepCount = map[string]int{
	"DH-S-49": 15, "DH-S-50": 9, "DH-S-51": 3, "DH-S-52": 14, "DH-S-53": 7, "DH-S-54": 8,
	"DH-S-55": 8, "DH-S-56": 10, "DH-S-57": 12, "DH-S-58": 19, "DH-S-59": 15,
}

// M5Steps are the steps an M5 stage record owes a row, in order: "49.1".."49.15".
func M5Steps(stage string) []string {
	n, _ := acceptance.StageNumber(stage)
	var out []string
	for i := 1; i <= m5StepCount[stage]; i++ {
		out = append(out, strconv.Itoa(n)+"."+strconv.Itoa(i))
	}
	return out
}

// M5Built reports whether an M5 stage closes with --built (every one but DH-S-58) and
// whether it is an M5 stage at all, as closure.Stories registers the story.
func M5Built(stage string) (built, known bool) {
	return m5Story.Built(stage)
}

// m5Story is harness:DSH-M5 as Stories registers it (implementation-plan Stage 1.1,
// C238): its eleven stages, every one but DH-S-58 a build stage, each record owing a
// row per impl.md step (M5Steps), and the M5 milestone, DH-S-58 and DH-S-59 closed
// (M5MilestoneBlockers adds the empty held-open register). Its stages are judged by
// M5Ready and M5Close (rule D-M5-1, the outcome vocabulary), and its entry state by
// M5BuiltBlockers, not by Story.Ready.
var m5Story = Story{
	ID:          M5Story,
	Stages:      M5Stages,
	BuildStages: slices.DeleteFunc(slices.Clone(M5Stages), func(s string) bool { return s == "DH-S-58" }),
	Obligations: func() map[string]Obligations {
		out := map[string]Obligations{}
		for _, s := range M5Stages {
			out[s] = Obligations{Steps: M5Steps(s)}
		}
		return out
	}(),
	Milestone: Milestone{Name: "M5", Closed: []string{"DH-S-58", "DH-S-59"}},
}

// M5BuiltBlockers are why an M5 build stage's record does not make the stage built for
// an entry line (ReadStageStates): a step it owes with no commit SHA, or a manual check
// or owner default not recorded. Built never waits for a guarded or DH-S-58 scenario
// (tech-spec sec. 0.2), so no scenario row and no guarded batch is judged here, and the
// stage need not be closed nor built-through advanced.
func M5BuiltBlockers(stage string, rec *Record) []string {
	return append(m5Story.Obligations[stage].Missing(rec, true), builtBlockers(rec)...)
}

// M5ModeProblem names the mismatch when built is not the mode stage closes in, or "".
func M5ModeProblem(stage string, built bool) string {
	want, known := M5Built(stage)
	switch {
	case !known || want == built:
		return ""
	case want:
		return fmt.Sprintf("%s is a build stage of %s: it closes with --built", stage, M5Story)
	}
	return fmt.Sprintf("%s is the acceptance stage of %s: it closes without --built", stage, M5Story)
}

// ReadS48State is DH-S-48's state under root (ReadStageStates): closed only on a closed
// ClosureRecord that passes S48Ready, which rule D-M5-1 waits for.
func ReadS48State(root string, x *acceptance.Index) (StageState, error) {
	st, err := ReadStageStates(root, x, []string{dm51Prior})
	return st[dm51Prior], err
}

// LintedBatchState is GuardedBatchState with the evidence lint: a record the lint
// faults counts no batch (M5-EV-3), so a batch that is otherwise complete is
// incomplete, and linted names the lint's problems that make it so.
func LintedBatchState(b GuardedBatch, rec *Record, s48Closed bool, lint EvidenceLint) (st BatchState, why, linted []string) {
	st, why = GuardedBatchState(b, rec, s48Closed)
	if st != BatchComplete || lint == nil {
		return st, why, nil
	}
	for _, l := range lint(rec) {
		linted = append(linted, fmt.Sprintf("guarded batch %s: %s", b.Step, l))
	}
	if len(linted) > 0 {
		return BatchIncomplete, linted, linted
	}
	return st, why, nil
}

// M5BatchStates are the states of the guarded batches steps under root, each read from
// the record of the stage that runs it (LintedBatchState), and the lint problems that
// leave a batch incomplete.
func M5BatchStates(root string, steps []string, s48Closed bool, lint EvidenceLint) (map[string]BatchState, []string, error) {
	out := map[string]BatchState{}
	var linted []string
	for _, step := range steps {
		rec, err := readDocument(root, RecordPath(M5Story, guardedStage(step)))
		if err != nil {
			return nil, nil, err
		}
		st, _, l := LintedBatchState(M5GuardedBatches[step], rec, s48Closed, lint)
		out[step], linted = st, append(linted, l...)
	}
	return out, linted, nil
}

// CheckM5StageEntryAt is CheckM5StageEntry over the states the records and the
// acceptance index under root give, each guarded record judged with lint, and each M5
// stage the entry needs closed judged by M5CloseLinted.
func CheckM5StageEntryAt(root, stage string, run M5Run, lint EvidenceLint) ([]string, error) {
	e, ok := M5StageEntries[stage]
	if !ok {
		return nil, fmt.Errorf("%s has no %s entry line (DH-S-49..DH-S-59)", stage, M5Story)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		return nil, err
	}
	need := slices.Concat(e.Built, e.Closed, []string{dm51Prior})
	slices.Sort(need)
	states, err := ReadStageStates(root, x, slices.Compact(need))
	if err != nil {
		return nil, err
	}
	// An M5 stage the entry needs closed (DH-S-58 for DH-S-59) is closed only when the
	// close command accepts its record, evidence lint included (M5CloseLinted); a
	// record reading closed that close refuses is named with its blockers.
	var refusedClosed []string
	for _, s := range e.Closed {
		if story, _ := StageStory(s); story != M5Story {
			continue
		}
		rec, err := readDocument(root, RecordPath(M5Story, s))
		if err != nil {
			return nil, err
		}
		if rec == nil || rec.Status != StatusClosed {
			continue
		}
		built, _ := M5Built(s)
		if refusal, blockers := M5CloseLinted(x, s, rec, built, states[dm51Prior], lint); refusal != "" {
			st := states[s]
			st.Closed, st.ClosedAt = false, ""
			states[s] = st
			refusedClosed = append(refusedClosed, fmt.Sprintf("%s: reads closed but close refuses it (%s): %s", rec.Path, refusal, summarize(blockers)))
		}
	}
	batches, linted, err := M5BatchStates(root, e.Guarded, states[dm51Prior].Closed, lint)
	if err != nil {
		return nil, err
	}
	linted = append(refusedClosed, linted...)
	out, err := CheckM5StageEntry(stage, run, states, batches)
	if len(out) == 0 {
		return out, err
	}
	return append(out, linted...), err
}

// M5ShapeProblems is ShapeProblems for an M5 stage record: the status line and the
// Steps and Scenarios sections with their columns. The closure record and the manual
// tables are judged at close, not in an open record's shape.
func M5ShapeProblems(rec *Record) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, rec.Path+": "+fmt.Sprintf(format, args...)) }
	switch rec.Status {
	case StatusMissing:
		add("no %q line", statusPrefix)
	case StatusInvalid:
		add("status line reads %q; want open or closed", rec.StatusValue)
	}
	for _, s := range []struct {
		heading string
		t       Table
		cols    []string
	}{
		{StepsHeading, rec.Steps, []string{"step", "deliverable", "commit"}},
		{ScenariosHeading, rec.Scenarios, []string{"scenario", "variant", "venue", "result", "artifacts"}},
	} {
		if !s.t.Present {
			add("no %q section", s.heading)
			continue
		}
		for _, c := range s.cols {
			if !s.t.Has(c) {
				add("%s has no %q column", s.heading, c)
			}
		}
	}
	return out
}

// EvidenceLint is the C238 evidence lint of an M5 stage record (TEC-5 rule 6,
// INV-M5-14): the problems it names, by record and line. harness-gate's evidence.go
// supplies it; nil lints nothing.
type EvidenceLint func(rec *Record) []string

// M5Lint is the one record judgement beyond its rows that every M5 command shares
// (ready, close, records, milestone and the entry's guarded batches): evidence, the
// C238 lint, and each excluded or failed row whose deliverables no design document
// names (BuiltNotDone's unmapped rows over proves, ReadProves; provesErr when the
// design documents cannot be read).
func M5Lint(evidence EvidenceLint, proves map[string][]string, provesErr error) EvidenceLint {
	return func(rec *Record) []string {
		var out []string
		if evidence != nil {
			out = evidence(rec)
		}
		if provesErr != nil {
			return append(out, fmt.Sprintf("the proving relationships cannot be read, so the deliverables left built, not done cannot be named: %v", provesErr))
		}
		_, unmapped := BuiltNotDone(strings.TrimSuffix(filepath.Base(filepath.FromSlash(rec.Path)), ".md"), rec, proves)
		return append(out, unmapped...)
	}
}

// M5CloseLinted is M5Close with the evidence lint, the one close judgement the close,
// records and milestone commands share: a record the lint faults is closed but not
// ready however its rows read.
func M5CloseLinted(x *acceptance.Index, stage string, rec *Record, built bool, s48 StageState, lint EvidenceLint) (string, []string) {
	refusal, blockers := M5Close(x, stage, rec, built, s48)
	if lint == nil {
		return refusal, blockers
	}
	if l := lint(rec); len(l) > 0 {
		blockers = append(blockers, l...)
		if refusal == "" {
			refusal = ClosedButNotReady
		}
	}
	return refusal, blockers
}

// CheckM5Records is "harness-gate records --story harness:DSH-M5": each of the eleven
// stage records exists with its shape, a row for every step it owes and no evidence
// lint problem; a record marked counted (Run kind) obeys D-M5-1 whatever its status
// line reads, and so does a DH-S-58 or DH-S-59 record holding a run (lateStageRuns);
// and a record reading closed passes M5CloseLinted while DH-S-48 is in
// state s48.
func CheckM5Records(root string, x *acceptance.Index, s48 StageState, lint EvidenceLint) []string {
	var out []string
	for _, stage := range M5Stages {
		rec, err := ReadRecord(root, M5Story, stage)
		if err != nil {
			out = append(out, err.Error())
			continue
		}
		out = append(out, M5ShapeProblems(rec)...)
		for _, m := range m5Story.Obligations[stage].Missing(rec, true) {
			out = append(out, rec.Path+": "+m)
		}
		if rec.RunKind == RunKindCounted {
			if why := CheckDM51(stage, M5GuardedCounted, s48); why != "" {
				out = append(out, fmt.Sprintf("%s: Run kind reads counted: %s", rec.Path, why))
			}
		}
		out = append(out, lateStageRuns(stage, rec, s48)...)
		if rec.Status == StatusClosed {
			built, _ := M5Built(stage)
			if refusal, blockers := M5CloseLinted(x, stage, rec, built, s48, lint); refusal != "" {
				out = append(out, fmt.Sprintf("%s: reads closed but close refuses it (%s): %s", rec.Path, refusal, summarize(blockers)))
			}
		} else if lint != nil {
			out = append(out, lint(rec)...)
		}
	}
	return out
}

// lateStageRuns are the runs a DH-S-58 or DH-S-59 record holds while DH-S-48 is in
// state s48 without a closed ClosureRecord: "no DH-S-58 or DH-S-59 run is recorded
// while DH-S-48 is open" (D-M5-1), whatever the record's status line or run kind reads.
// Each scenario row with a result is such a run, except a gate row (always admitted);
// a skeleton with no result recorded, or with ResultPending, holds none.
func lateStageRuns(stage string, rec *Record, s48 StageState) []string {
	if stage != "DH-S-58" && stage != "DH-S-59" {
		return nil
	}
	why := CheckDM51(stage, M5AcceptanceRun, s48)
	if why == "" {
		return nil
	}
	var out []string
	for _, r := range rec.Scenarios.Rows {
		result := strings.TrimSpace(r.Get("result"))
		if result == "" || result == "--" || strings.EqualFold(result, ResultPending) || strings.EqualFold(r.Get("venue"), "gate") {
			continue
		}
		out = append(out, fmt.Sprintf("%s:%d: %s reads %q, a recorded run: %s", rec.Path, r.Line, r.Get("scenario"), result, why))
	}
	return out
}

// M5MilestoneBlockers is the M5 milestone predicate over the stage records (M5-DOD-6):
// DH-S-58 and DH-S-59 close (M5CloseLinted, so with the evidence lint) while DH-S-48 is
// in state s48, and the held-open register reads empty, an item closing only when its
// step has a commit in its stage record and that stage's guarded batches are complete
// (M5StepClosed).
func M5MilestoneBlockers(x *acceptance.Index, records map[string]*Record, s48 StageState, lint EvidenceLint) []string {
	var out []string
	for _, stage := range []string{"DH-S-58", "DH-S-59"} {
		rec := records[stage]
		if rec == nil {
			out = append(out, fmt.Sprintf("%s has no record %s", stage, RecordPath(M5Story, stage)))
			continue
		}
		built, _ := M5Built(stage)
		if refusal, blockers := M5CloseLinted(x, stage, rec, built, s48, lint); refusal != "" {
			out = append(out, fmt.Sprintf("%s is not closed (%s): %s", stage, refusal, summarize(blockers)))
		}
	}
	return append(out, M5RegisterBlockers(M5StepClosed(records, s48.Closed, lint))...)
}

// M5StepClosed reports, for a step of the held-open register, whether its stage record
// gives it a commit and every guarded batch that stage runs is complete, the record
// passing lint (LintedBatchState; the register closes "when steps 50.8 and 52.13 are
// recorded built and their batches counted").
func M5StepClosed(records map[string]*Record, s48Closed bool, lint EvidenceLint) func(step string) bool {
	return func(step string) bool {
		stage := guardedStage(step)
		rec := records[stage]
		if rec == nil || !slices.ContainsFunc(rec.Steps.Rows, func(r Row) bool {
			return r.Get("step") == step && shaPattern.MatchString(r.Get("commit"))
		}) {
			return false
		}
		for k, b := range M5GuardedBatches {
			if guardedStage(k) != stage {
				continue
			}
			if st, _, _ := LintedBatchState(b, rec, s48Closed, lint); st != BatchComplete {
				return false
			}
		}
		return true
	}
}

var (
	scenarioHeading    = regexp.MustCompile(`^#{2,6} (DH-E-[A-Z][A-Z0-9]*-[1-9][0-9]*)\b`)
	deliverableHeading = regexp.MustCompile(`^#{2,6} (DH-D-[A-Z][A-Z0-9]*-[1-9][0-9]*)\b`)
	deliverableRef     = regexp.MustCompile(`\bDH-D-[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
	scenarioRef        = regexp.MustCompile(`\bDH-E-[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
)

// doneWhen opens a deliverable's "Done when." clause, which names the scenarios that
// must pass for it to be done, so each of them proves it.
const doneWhen = "**Done when.**"

// ProvesDirs are the design documents that relate scenarios to the deliverables they
// prove: a scenario section's "- **Proves.** DH-D-..." line (under "#### DH-E-...") and
// a deliverable section's "**Done when.** ... DH-E-..." clause (under "### DH-D-...";
// a library scenario such as DH-E-ELECTRONUPDATER-2 proves its deliverable only so).
var ProvesDirs = []string{"docs/harness/areas", "docs/harness/libs"}

// ReadProves maps each scenario to the deliverables it proves, from ProvesDirs under
// root; a missing directory gives none.
func ReadProves(root string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, dir := range ProvesDirs {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*.md"))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if err := readProves(f, out); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func readProves(path string, out map[string][]string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	add := func(scenario string, ds ...string) {
		for _, d := range ds {
			if !slices.Contains(out[scenario], d) {
				out[scenario] = append(out[scenario], d)
			}
		}
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	var scenario, deliverable string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			scenario, deliverable = "", ""
			if m := scenarioHeading.FindStringSubmatch(line); m != nil {
				scenario = m[1]
			} else if m := deliverableHeading.FindStringSubmatch(line); m != nil {
				deliverable = m[1]
			}
			continue
		}
		if scenario != "" && strings.HasPrefix(line, "- **Proves.**") {
			add(scenario, deliverableRef.FindAllString(line, -1)...)
		}
		if _, clause, ok := strings.Cut(line, doneWhen); ok && deliverable != "" {
			for _, s := range scenarioRef.FindAllString(clause, -1) {
				add(s, deliverable)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", filepath.ToSlash(path), err)
	}
	return nil
}
